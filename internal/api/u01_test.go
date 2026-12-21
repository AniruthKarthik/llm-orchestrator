package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/secrets"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func u01TestServer(t *testing.T) (*Server, store.Store, string) {
	t.Helper()
	srv, _ := testServer(t)
	srv.apiKey = "owner-secret-key-u01"
	if err := srv.EnableVault(testVaultKey(t)); err != nil {
		t.Fatalf("enable vault: %v", err)
	}
	return srv, srv.store, srv.apiKey
}

func u01Do(t *testing.T, h http.Handler, method, path, apiKey string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("encode body: %v", err)
		}
	}
	req := httptest.NewRequest(method, "http://example.test"+path, &buf)
	req.Header.Set("Origin", "http://example.test")
	req.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

func TestU01AgentPublishPreservesToolsAndWorkflowValidate(t *testing.T) {
	srv, st, ownerKey := u01TestServer(t)
	h := srv.Routes()

	rr := u01Do(t, h, http.MethodPost, "/api/v1/members", ownerKey, map[string]any{
		"id":   "reader-u01",
		"role": "reader",
		"kind": "user",
	})
	if rr.Code != http.StatusCreated {
		t.Fatalf("create reader: %d %s", rr.Code, rr.Body.String())
	}
	var memberResp struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &memberResp); err != nil {
		t.Fatal(err)
	}

	// Publish versioned agent with capabilities/tools.
	rr = u01Do(t, h, http.MethodPost, "/api/v1/catalog/agents", ownerKey, core.AgentSpec{
		ID:           "ops-analyst",
		Name:         "Ops Analyst",
		Description:  "Analyzes weekly ops metrics",
		Role:         "RESEARCHER",
		Provider:     "u01-provider",
		Model:        "u01-model",
		SystemPrompt: "Be concise.",
		Capabilities: []string{"web_search", "sheets_read"},
	})
	if rr.Code != http.StatusCreated {
		t.Fatalf("save agent version: %d %s", rr.Code, rr.Body.String())
	}
	rr = u01Do(t, h, http.MethodPost, "/api/v1/catalog/agents/ops-analyst/versions/1/publish", ownerKey, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("publish agent version: %d %s", rr.Code, rr.Body.String())
	}

	// GET /api/v1/agents surfaces published tools directly.
	rr = u01Do(t, h, http.MethodGet, "/api/v1/agents", ownerKey, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("list agents: %d %s", rr.Code, rr.Body.String())
	}
	var agentsList []store.AgentRecord
	if err := json.Unmarshal(rr.Body.Bytes(), &agentsList); err != nil {
		t.Fatal(err)
	}
	if len(agentsList) != 1 || len(agentsList[0].Tools) != 2 || agentsList[0].Tools[0] != "web_search" {
		t.Fatalf("expected published agent with tools, got %+v", agentsList)
	}

	// Validate a valid workflow graph with an explicit configured agent + provider/model (credential-backed).
	validReq := map[string]any{
		"name": "Ops Weekly",
		"tasks": []map[string]any{
			{
				"id":               "t1",
				"name":             "Collect",
				"agentId":          "ops-analyst",
				"provider":         "u01-provider",
				"model":            "u01-model",
				"options":          map[string]any{"credential": "cred-u01"},
				"input":            map[string]any{"prompt": "Gather metrics"},
				"requiresApproval": true,
			},
			{
				"id":           "t2",
				"name":         "Summarize",
				"dependencies": []string{"t1"},
				"provider":     "u01-provider",
				"model":        "u01-model",
				"options":      map[string]any{"credential": "cred-u01"},
				"input":        map[string]any{"prompt": "Write report"},
			},
		},
	}
	rr = u01Do(t, h, http.MethodPost, "/api/v1/workflows/validate", ownerKey, validReq)
	if rr.Code != http.StatusOK {
		t.Fatalf("validate valid graph: %d %s", rr.Code, rr.Body.String())
	}
	var valResp struct {
		Valid  bool  `json:"valid"`
		Stages []any `json:"stages"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &valResp); err != nil {
		t.Fatal(err)
	}
	if !valResp.Valid || len(valResp.Stages) != 2 {
		t.Fatalf("expected valid 2-stage plan, got %+v", valResp)
	}

	// Creating the workflow preserves explicit agentId instead of overwriting with generated-.
	rr = u01Do(t, h, http.MethodPost, "/api/v1/workflows", ownerKey, validReq)
	if rr.Code != http.StatusCreated {
		t.Fatalf("create workflow: %d %s", rr.Code, rr.Body.String())
	}
	var wfRec store.WorkflowRecord
	if err := json.Unmarshal(rr.Body.Bytes(), &wfRec); err != nil {
		t.Fatal(err)
	}
	tasks, err := st.GetWorkflowTasks(context.Background(), wfRec.ID)
	if err != nil {
		t.Fatal(err)
	}
	foundAgent := false
	for _, tk := range tasks {
		if tk.ID == "t1" && tk.AgentID == "ops-analyst" {
			foundAgent = true
		}
	}
	if !foundAgent {
		t.Fatalf("expected t1 to preserve explicit agentId ops-analyst, got %+v", tasks)
	}

	// Cycle graph is rejected with valid: false.
	cycleReq := map[string]any{
		"name": "Cyclic",
		"tasks": []map[string]any{
			{"id": "a", "name": "A", "dependencies": []string{"b"}},
			{"id": "b", "name": "B", "dependencies": []string{"a"}},
		},
	}
	rr = u01Do(t, h, http.MethodPost, "/api/v1/workflows/validate", ownerKey, cycleReq)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for cyclic graph, got %d %s", rr.Code, rr.Body.String())
	}

	// Unknown explicit agentId is rejected with valid: false.
	unknownAgent := map[string]any{
		"name": "Bad Agent",
		"tasks": []map[string]any{
			{"id": "a", "name": "A", "agentId": "does-not-exist"},
		},
	}
	rr = u01Do(t, h, http.MethodPost, "/api/v1/workflows/validate", ownerKey, unknownAgent)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unknown agentId, got %d %s", rr.Code, rr.Body.String())
	}

	// Reader cannot call validate.
	rr = u01Do(t, h, http.MethodPost, "/api/v1/workflows/validate", memberResp.Key, validReq)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for reader validate, got %d %s", rr.Code, rr.Body.String())
	}
}

func TestU01TriggerTestDryRunAndRBAC(t *testing.T) {
	srv, st, ownerKey := u01TestServer(t)
	h := srv.Routes()

	rr := u01Do(t, h, http.MethodPost, "/api/v1/members", ownerKey, map[string]any{
		"id": "reader-trg", "role": "reader", "kind": "user",
	})
	if rr.Code != http.StatusCreated {
		t.Fatalf("create reader: %d %s", rr.Code, rr.Body.String())
	}
	var memberResp struct {
		Key string `json:"key"`
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &memberResp)

	rr = u01Do(t, h, http.MethodPost, "/api/v1/workflows", ownerKey, map[string]any{
		"id":   "wf-u01-trg",
		"name": "Trigger Target",
		"tasks": []map[string]any{
			{"id": "t1", "name": "Step 1", "input": map[string]any{"prompt": "hi"}},
		},
	})
	if rr.Code != http.StatusCreated {
		t.Fatalf("create workflow: %d %s", rr.Code, rr.Body.String())
	}

	rr = u01Do(t, h, http.MethodPost, "/api/v1/triggers", ownerKey, map[string]any{
		"id":         "trg-u01",
		"name":       "Lead Hook",
		"source":     "webhook",
		"eventType":  "lead.created",
		"workflowId": "wf-u01-trg",
		"secretRef":  "sec-trg-u01",
		"enabled":    true,
	})
	if rr.Code != http.StatusCreated {
		t.Fatalf("create trigger: %d %s", rr.Code, rr.Body.String())
	}

	// Dry-run reports ok=false while secret is missing.
	rr = u01Do(t, h, http.MethodPost, "/api/v1/triggers/trg-u01/test", ownerKey, map[string]any{
		"eventType": "lead.created",
	})
	if rr.Code != http.StatusOK {
		t.Fatalf("test trigger (no secret): %d %s", rr.Code, rr.Body.String())
	}
	var resp struct {
		OK     bool `json:"ok"`
		Checks []struct {
			Name string `json:"name"`
			OK   bool   `json:"ok"`
		} `json:"checks"`
		PreviewEvent map[string]any `json:"previewEvent"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.OK {
		t.Fatalf("expected ok=false when secret missing, got %+v", resp)
	}

	// Store signing secret under connector:trigger:<id> scope.
	err := srv.vault.Put(context.Background(), "sec-trg-u01", secrets.Scope{
		AgentID:  "connector:trigger:trg-u01",
		Provider: "webhook",
		Action:   "connector.client",
	}, "super-secret-signing-value", time.Now().UTC().Add(24*time.Hour))
	if err != nil {
		t.Fatalf("store secret: %v", err)
	}

	// Matching eventType succeeds and redacts secrets in preview.
	rr = u01Do(t, h, http.MethodPost, "/api/v1/triggers/trg-u01/test", ownerKey, map[string]any{
		"eventType": "lead.created",
		"payload":   map[string]any{"token": "should-be-redacted", "email": "ops@example.com"},
	})
	if rr.Code != http.StatusOK {
		t.Fatalf("test trigger (healthy): %d %s", rr.Code, rr.Body.String())
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.OK {
		t.Fatalf("expected ok=true for healthy trigger, got %s", rr.Body.String())
	}
	payloadMap, _ := resp.PreviewEvent["payload"].(map[string]any)
	if payloadMap["token"] != "[REDACTED]" {
		t.Fatalf("expected token to be redacted in previewEvent, got %+v", payloadMap)
	}

	// Mismatched eventType fails event_filter check.
	rr = u01Do(t, h, http.MethodPost, "/api/v1/triggers/trg-u01/test", ownerKey, map[string]any{
		"eventType": "other.event",
	})
	_ = json.Unmarshal(rr.Body.Bytes(), &resp)
	if resp.OK {
		t.Fatalf("expected ok=false for mismatched eventType")
	}

	// Expired subscription fails subscription check.
	past := time.Now().UTC().Add(-time.Hour)
	if err := st.UpdateTriggerCursorAndSubscription(context.Background(), "trg-u01", "", "sub-1", &past); err != nil {
		t.Fatal(err)
	}
	rr = u01Do(t, h, http.MethodPost, "/api/v1/triggers/trg-u01/test", ownerKey, map[string]any{
		"eventType": "lead.created",
	})
	_ = json.Unmarshal(rr.Body.Bytes(), &resp)
	if resp.OK {
		t.Fatalf("expected ok=false for expired subscription")
	}

	// Reader forbidden.
	rr = u01Do(t, h, http.MethodPost, "/api/v1/triggers/trg-u01/test", memberResp.Key, nil)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for reader trigger test, got %d %s", rr.Code, rr.Body.String())
	}
}
