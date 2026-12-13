package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
)

const testTriggerKey = "workflow-trigger-test-credential"

func TestWorkflowTriggerKeyConfiguration(t *testing.T) {
	valid := fmt.Sprintf(`{"build":%q}`, testTriggerKey)
	for _, tc := range []struct {
		name, raw, admin string
		wantError        bool
	}{
		{"unset", "", "", false},
		{"empty map", "{}", "", false},
		{"valid", valid, "admin", false},
		{"missing admin", valid, "", true},
		{"admin overlap", valid, testTriggerKey, true},
		{"duplicate name", fmt.Sprintf(`{"build":%q,"build":%q}`, testTriggerKey, testTriggerKey+"2"), "admin", true},
		{"reused key", fmt.Sprintf(`{"build":%q,"test":%q}`, testTriggerKey, testTriggerKey), "admin", true},
		{"invalid name", fmt.Sprintf(`{"with/slash":%q}`, testTriggerKey), "admin", true},
		{"short key", `{"build":"short"}`, "admin", true},
		{"invalid header character", fmt.Sprintf(`{"build":%q}`, testTriggerKey+","), "admin", true},
		{"non-string value", `{"build":1}`, "admin", true},
		{"unfinished object", valid[:len(valid)-1], "admin", true},
		{"additional object", valid + "{}", "admin", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseWorkflowTriggerKeys(tc.raw, tc.admin)
			if (err != nil) != tc.wantError {
				t.Fatalf("error = %v, want error = %t", err, tc.wantError)
			}
			if err != nil && strings.Contains(err.Error(), testTriggerKey) {
				t.Fatal("error exposed the credential")
			}
		})
	}
}

func TestWorkflowTriggerScope(t *testing.T) {
	providers.Register(fakeWorkflowProvider{})
	defer providers.Clear()
	server, db := testServer(t)
	server.apiKey = "admin"
	keys, err := ParseWorkflowTriggerKeys(fmt.Sprintf(`{"build":%q}`, testTriggerKey), server.apiKey)
	if err != nil {
		t.Fatal(err)
	}
	server.SetWorkflowTriggerKeys(keys)
	router := server.Routes()

	request := func(method, path, authorization, apiKey, idempotencyKey, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", authorization)
		req.Header.Set("X-API-Key", apiKey)
		req.Header.Set("Idempotency-Key", idempotencyKey)
		response := httptest.NewRecorder()
		router.ServeHTTP(response, req)
		if response.Code != want {
			t.Fatalf("%s %s: got %d, want %d: %s", method, path, response.Code, want, response.Body)
		}
		return response
	}
	const workflows = "/api/v1/workflows"
	const executions = "/api/v1/executions"
	for _, workflow := range []string{"build", "other"} {
		definition := fmt.Sprintf(`{"id":%q,"name":"Workflow","tasks":[{"id":"task","name":"Task","provider":"r1-fake","model":"fake-model","systemPrompt":"private prompt"}]}`, workflow)
		request(http.MethodPost, workflows, "", "admin", "", definition, http.StatusCreated)
	}
	other := request(http.MethodPost, workflows+"/other/execute", "Bearer admin", "", "delivery-1", "", http.StatusAccepted)
	bearer := "Bearer " + testTriggerKey
	build := workflows + "/build/execute"
	request(http.MethodPost, build, testTriggerKey, "", "delivery-1", "", http.StatusUnauthorized)
	request(http.MethodPost, build, "", "", "delivery-1", "", http.StatusUnauthorized)
	request(http.MethodPost, build, bearer, "", "", "", http.StatusBadRequest)
	request(http.MethodPost, workflows+"/%6fther/execute", bearer, "", "delivery-1", "", http.StatusForbidden)

	start := request(http.MethodPost, build, bearer, "", "delivery-1", "", http.StatusAccepted)
	statusPath := start.Header().Get("Location")
	var result map[string]string
	if err := json.Unmarshal(start.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result["runId"] == "" || statusPath != executions+"/"+result["runId"]+"/status" {
		t.Fatalf("unexpected start location %q, result %v", statusPath, result)
	}
	duplicate := request(http.MethodPost, build, "", testTriggerKey, "delivery-1", "", http.StatusAccepted)
	if duplicate.Header().Get("Location") != statusPath {
		t.Fatalf("duplicate returned %q, want %q", duplicate.Header().Get("Location"), statusPath)
	}

	detailPath := strings.TrimSuffix(statusPath, "/status")
	for _, path := range []string{workflows, workflows + "/build", executions, detailPath, detailPath + "/trace", "/api/v1/artifacts", "/api/v1/ws"} {
		request(http.MethodGet, path, bearer, "", "", "", http.StatusForbidden)
	}
	for _, path := range []string{detailPath + "/cancel", detailPath + "/resume", workflows + "/build/tasks/task/approve"} {
		request(http.MethodPost, path, bearer, "", "", "", http.StatusForbidden)
	}
	request(http.MethodPut, workflows+"/build", bearer, "", "", "", http.StatusForbidden)
	request(http.MethodGet, other.Header().Get("Location")+"/status", bearer, "", "", "", http.StatusNotFound)
	request(http.MethodGet, executions+"/missing/status", bearer, "", "", "", http.StatusNotFound)
	request(http.MethodGet, detailPath, "", "admin", "", "", http.StatusOK)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := server.executor.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	status := request(http.MethodGet, statusPath, bearer, "", "", "", http.StatusOK)
	var snapshot map[string]string
	if err := json.Unmarshal(status.Body.Bytes(), &snapshot); err != nil {
		t.Fatal(err)
	}
	if len(snapshot) != 3 || snapshot["runId"] != result["runId"] || snapshot["workflowId"] != "build" ||
		snapshot["status"] != "COMPLETED" || status.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("unexpected scoped status %v, headers %v", snapshot, status.Header())
	}
	runs, err := db.ListRuns(ctx, "build", "", 10)
	if err != nil || len(runs) != 1 || runs[0].ID != result["runId"] {
		t.Fatalf("unexpected run history %v, error %v", runs, err)
	}
	admin := request(http.MethodPost, build, "Bearer admin", "", "delivery-1", "", http.StatusAccepted)
	if admin.Header().Get("Location") == detailPath {
		t.Fatal("admin and scoped trigger shared a deduplication key")
	}
	if err := server.executor.Wait(ctx); err != nil {
		t.Fatal(err)
	}
}
