package api

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

type testTransport func(*http.Request) (*http.Response, error)

func (f testTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestVaultExecution(t *testing.T) {
	s, db := testServer(t)
	s.apiKey = "owner-key"
	if err := s.EnableVault(base64.StdEncoding.EncodeToString(make([]byte, 32))); err != nil {
		t.Fatal(err)
	}
	h := s.Routes()
	const secret = "test-only-provider-secret"
	original := http.DefaultTransport
	defer func() { http.DefaultTransport = original }()
	calls := 0
	http.DefaultTransport = testTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Header.Get("Authorization") != "Bearer "+secret || r.URL.Host != "api.openai.com" {
			t.Error("missing provider credential")
		}
		body, err := io.ReadAll(r.Body)
		if err != nil || strings.Contains(string(body), secret) {
			t.Error("credential passed into prompt")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"choices":[{"message":{"content":"complete"}}]}`))}, nil
	})
	request := func(method, path, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "/api/v1"+path, strings.NewReader(body))
		req.Header.Set("X-API-Key", s.apiKey)
		res := httptest.NewRecorder()
		h.ServeHTTP(res, req)
		if res.Code != want || strings.Contains(res.Body.String(), secret) {
			t.Fatalf("%s %s status %d, want %d or secret disclosure", method, path, res.Code, want)
		}
		return res
	}
	request("POST", "/workflows", `{"id":"report","name":"Report","tasks":[{"id":"summary","name":"Summary","provider":"openai","model":"test","options":{"credential":"reports"}}]}`, 201)
	task, err := db.GetTask(t.Context(), "report", "summary")
	if err != nil {
		t.Fatal(err)
	}
	request("PUT", "/credentials/reports", `{"scope":{"agentId":"`+task.AgentID+`","provider":"openai","action":"generate"},"secret":"`+secret+`","expiresAt":"`+time.Now().Add(time.Hour).UTC().Format(time.RFC3339)+`"}`, 204)
	run := func(status string) {
		t.Helper()
		res := request("POST", "/workflows/report/execute", "", 202)
		var result struct{ RunID string }
		if err := json.Unmarshal(res.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if err := s.executor.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
		detail, err := db.GetRun(t.Context(), result.RunID)
		if err != nil || detail.Status != status || detail.Definition.RequestedBy != "owner" {
			t.Fatalf("status %q, actor %q, err %v", detail.Status, detail.Definition.RequestedBy, err)
		}
		request("GET", "/executions/"+result.RunID+"/trace", "", 200)
	}
	run(store.RunCompleted)
	request("DELETE", "/credentials/reports", "", 204)
	run(store.RunFailed)
	if calls != 1 {
		t.Fatal("calls", calls)
	}
}
