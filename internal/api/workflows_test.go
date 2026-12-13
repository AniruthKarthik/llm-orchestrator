package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/agents"
	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/executor"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func testServer(t *testing.T) (*Server, *store.MemoryStore) {
	t.Helper()
	t.Setenv("API_KEY", "")
	t.Setenv("ENABLE_COMPOSE_EDITING", "")
	s := store.NewMemoryStore()
	return newTestServer(t, s), s
}

func newTestServer(t *testing.T, s *store.MemoryStore) *Server {
	t.Helper()
	bus := events.NewEventBus(1)
	e := executor.NewExecutor(executor.NewWorkerRegistry(), agents.NewAgentRegistry(),
		core.NewMemoryRegistry(), core.NewToolRegistry(), core.NewToolPolicy(), bus, s)
	api := NewServer(e, s, bus, "memory")
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := api.Shutdown(ctx); err != nil {
			t.Error(err)
		}
		if err := bus.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	})
	return api
}

func sendRequest(t *testing.T, handler http.Handler, method, path, body string, want int) *httptest.ResponseRecorder {
	t.Helper()
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(method, path, strings.NewReader(body)))
	if response.Code != want {
		t.Fatalf("%s %s: got %d, want %d: %s", method, path, response.Code, want, response.Body)
	}
	return response
}

type fakeWorkflowProvider struct{}

func (fakeWorkflowProvider) Generate(_ context.Context, req providers.GenerateRequest) (*providers.GenerateResponse, error) {
	return &providers.GenerateResponse{Model: req.Model, Content: req.Messages[0].Content}, nil
}
func (fakeWorkflowProvider) Name() string                         { return "r1-fake" }
func (fakeWorkflowProvider) Capabilities() providers.Capabilities { return providers.Capabilities{} }
func (fakeWorkflowProvider) ListModels(context.Context) ([]string, error) {
	return []string{"fake-model"}, nil
}
func (fakeWorkflowProvider) Stream(context.Context, providers.GenerateRequest) (<-chan providers.StreamChunk, <-chan error) {
	return nil, nil
}

func TestWorkflowDefinitionAndExclusiveRun(t *testing.T) {
	providers.Register(fakeWorkflowProvider{})
	defer providers.Clear()
	server, s := testServer(t)
	router := server.Routes()
	const collection = "/api/v1/workflows"
	const path = collection + "/example"
	const def = `{"id":"example","name":"Example","tasks":[{"id":"task","name":"Task","provider":"r1-fake","model":"fake-model","systemPrompt":"first prompt","requiresApproval":true,"timeoutMs":5000}]}`
	sendRequest(t, router, "POST", collection, def, 201)
	sendRequest(t, router, "POST", collection, def, 409)
	sendRequest(t, router, "PUT", path, `{"name":"Bad","tasks":[{"id":"task","name":"One"},{"id":"task","name":"Two"}]}`, 400)
	sendRequest(t, router, "POST", path+"/execute", "", 202)

	var approval executor.Approval
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		res := sendRequest(t, router, "GET", "/api/v1/approvals", "", 200)
		var pending []executor.Approval
		if err := json.Unmarshal(res.Body.Bytes(), &pending); err != nil {
			t.Fatal(err)
		}
		if len(pending) == 1 {
			approval = pending[0]
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if approval.ID == "" {
		t.Fatal("approval did not appear")
	}
	sendRequest(t, router, "POST", path+"/execute", "", 409)
	sendRequest(t, router, "PUT", path, def, 409)
	sendRequest(t, router, "DELETE", path, "", 409)
	sendRequest(t, router, "POST", path+"/tasks/task/approve", `{"approvalId":"`+approval.ID+`"}`, 200)
	sendRequest(t, router, "POST", path+"/tasks/task/approve", `{"approvalId":"`+approval.ID+`"}`, 409)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := server.executor.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	record, err := s.GetTask(t.Context(), "example", "task")
	if err != nil || record.Status != "COMPLETED" || !strings.Contains(record.Output["output"].(string), "first prompt") {
		t.Fatalf("unexpected task %+v, %v", record, err)
	}

	// The next server must load the new prompt from storage after restart.
	next := strings.ReplaceAll(strings.ReplaceAll(def, "first prompt", "edited prompt"), "true", "false")
	sendRequest(t, router, "PUT", path, next, 200)
	restarted := newTestServer(t, s)
	router = restarted.Routes()
	sendRequest(t, router, "POST", path+"/execute", "", 202)
	if err := restarted.executor.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	res := sendRequest(t, router, "GET", "/api/v1/artifacts?workflowId=example&taskId=task", "", 200)
	if !strings.Contains(res.Body.String(), "edited prompt") || strings.Contains(res.Body.String(), "first prompt") {
		t.Fatalf("unexpected current artifact: %s", res.Body)
	}
	res = sendRequest(t, router, "GET", "/api/v1/artifacts?workflowId=other&taskId=task", "", 200)
	if strings.TrimSpace(res.Body.String()) != "[]" {
		t.Fatalf("artifact escaped workflow scope: %s", res.Body)
	}
}

func TestBrowserSessionAndCSRF(t *testing.T) {
	server, _ := testServer(t)
	server.apiKey = "test-key"
	handler := server.Routes()
	sendRequest(t, handler, "GET", "/api/v1/workflows", "", 401)
	sendRequest(t, handler, "GET", "/login", "", 404)
	request := func(method, url, origin, csrf, body string, cookie *http.Cookie, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "http://example.test"+url, strings.NewReader(body))
		r.Header.Set("Origin", origin)
		r.Header.Set("X-CSRF-Token", csrf)
		if cookie != nil {
			r.AddCookie(cookie)
		}
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, r)
		if res.Code != want {
			t.Fatalf("%s %s: got %d, want %d: %s", method, url, res.Code, want, res.Body)
		}
		return res
	}
	request("POST", "/api/v1/session", "http://foreign.test", "", `{"apiKey":"test-key"}`, nil, 403)
	login := request("POST", "/api/v1/session", "http://example.test", "", `{"apiKey":"test-key"}`, nil, 200)
	cookie := login.Result().Cookies()[0]
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode {
		t.Fatalf("invalid cookie attributes: %+v", cookie)
	}
	var body struct{ CSRFToken string }
	if err := json.Unmarshal(login.Body.Bytes(), &body); err != nil || body.CSRFToken == "" {
		t.Fatalf("invalid session response: %s, %v", login.Body, err)
	}
	request("GET", "/api/v1/session", "", "", "", cookie, 200)
	request("GET", "/api/v1/workflows", "", "", "", cookie, 200)
	request("POST", "/api/v1/workflows", "http://example.test", "", `{"name":"Draft"}`, cookie, 403)
	request("POST", "/api/v1/workflows", "http://foreign.test", body.CSRFToken, `{"name":"Draft"}`, cookie, 403)
	request("POST", "/api/v1/workflows", "http://example.test", body.CSRFToken, `{"name":"Draft"}`, cookie, 201)
	request("GET", "/api/v1/config/compose", "", "", "", cookie, 404)

	r := httptest.NewRequest("GET", "http://example.test/api/v1/ws", nil)
	r.AddCookie(cookie)
	r.Header.Set("Origin", "http://foreign.test")
	r.Header.Set("Connection", "Upgrade")
	r.Header.Set("Upgrade", "websocket")
	r.Header.Set("Sec-WebSocket-Version", "13")
	r.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, r)
	if res.Code != 403 {
		t.Fatalf("foreign WebSocket Origin got %d", res.Code)
	}
}

func TestShutdownFinishesApprovalAndStopsAdmission(t *testing.T) {
	server, s := testServer(t)
	router := server.Routes()
	const base = "/api/v1/workflows"
	sendRequest(t, router, "POST", base,
		`{"id":"shutdown","name":"Shutdown","tasks":[{"id":"task","name":"Task","requiresApproval":true}]}`, 201)
	sendRequest(t, router, "POST", base+"/shutdown/execute", "", 202)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := server.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	task, err := s.GetTask(t.Context(), "shutdown", "task")
	if err != nil || task.Status != "CANCELED" || task.FinishedAt == nil {
		t.Fatalf("shutdown left a nonterminal task: %+v, %v", task, err)
	}
	sendRequest(t, router, "POST", base+"/shutdown/execute", "", 503)
}

func TestDraftValidation(t *testing.T) {
	server, _ := testServer(t)
	router := server.Routes()
	for _, body := range []string{
		`{"name":" "}`,
		`{"name":"test","timeoutMs":9223372036854775807}`,
		`{"name":"test","tasks":[{"id":"one","name":"One","dependencies":["two"]},{"id":"two","name":"Two","dependencies":["one"]}]}`,
		`{"name":"test","tasks":[{"id":"one","name":"One","maxRetries":21}]}`,
		`{"name":"test","tasks":[{"id":"one","name":"One","outputSchema":{"field":"unknown"}}]}`,
		`{"name":"test"} {"name":"extra"}`,
	} {
		sendRequest(t, router, "POST", "/api/v1/workflows", body, 400)
	}
	sendRequest(t, router, "POST", "/api/v1/workflows",
		`{"id":"draft","name":"Draft","tasks":[{"id":"one","name":"One","provider":"still-configuring","timeoutMs":7}]}`, 201)
	sendRequest(t, router, "POST", "/api/v1/workflows/draft/execute", "", 400)
}
