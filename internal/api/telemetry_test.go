package api

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func TestTelemetryBudgetRBACExportAndReadOnlyReplay(t *testing.T) {
	providers.Register(fakeWorkflowProvider{})
	defer providers.Clear()
	server, storage := testServer(t)
	server.apiKey = "owner-key"
	h := server.Routes()

	req := func(key, method, path, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "http://example.test/api/v1"+path, strings.NewReader(body))
		r.Header.Set("Origin", "http://example.test")
		if key != "" {
			r.Header.Set("Authorization", "Bearer "+key)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s got %d want %d: %s", method, path, w.Code, want, w.Body)
		}
		return w
	}

	// Create reader member; verify PUT /budget is owner-only while GET endpoints are readable.
	mRes := req("owner-key", "POST", "/members", `{"id":"reader-1","role":"reader","kind":"user"}`, 201)
	var grant struct{ Key string }
	_ = json.Unmarshal(mRes.Body.Bytes(), &grant)

	req(grant.Key, "PUT", "/budget", `{"maxTokensPerDay":10}`, 403)
	req(grant.Key, "GET", "/budget", "", 200)
	req(grant.Key, "GET", "/alerts", "", 200)
	req(grant.Key, "GET", "/metrics/export", "", 200)

	// Owner sets tight budget and triggers budget-exhausted run.
	req("owner-key", "PUT", "/budget", `{"maxTokensPerDay":10,"maxSpendUsdMicros":100,"maxConcurrentRuns":2}`, 200)
	req("owner-key", "POST", "/workflows", `{"id":"wf-t","name":"Telemetry WF","tasks":[{"id":"t1","name":"Gen","provider":"r1-fake","model":"fake-model","input":{"prompt":"hi"}}]}`, 201)
	execRes := req("owner-key", "POST", "/workflows/wf-t/execute", "", 202)
	var accepted struct{ RunID string }
	_ = json.Unmarshal(execRes.Body.Bytes(), &accepted)
	if err := server.executor.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}

	// Trigger dropped live delivery so dropped_live_events alert activates alongside budget_exhausted.
	server.eb.RecordDroppedDelivery()
	prom := req(grant.Key, "GET", "/metrics/export?format=prometheus", "", 200)
	body := prom.Body.String()
	for _, metric := range []string{
		"orchestrator_workflows_failed",
		"orchestrator_events_dropped_total",
		"orchestrator_budget_used_tokens",
		"orchestrator_active_alerts",
	} {
		if !strings.Contains(body, metric) {
			t.Fatalf("prometheus export missing %s:\n%s", metric, body)
		}
	}

	// Seed an unpriced token event and check unpriced usage + dropped alert in GET /metrics.
	_ = storage.SaveEvent(t.Context(), store.EventRecord{
		ID: "tok-1", RunID: accepted.RunID, WorkflowID: "wf-t", Type: string(events.TaskTokenUsage),
		Payload: map[string]any{"provider": "r1-fake", "model": "unpriced-m", "prompt_tokens": 3, "completion_tokens": 2, "total_tokens": 5},
	})
	metricsRes := req(grant.Key, "GET", "/metrics", "", 200)
	var metrics struct {
		UnpricedCalls  int      `json:"unpricedCalls"`
		UnpricedModels []string `json:"unpricedModels"`
		Alerts         []struct {
			Code string `json:"code"`
		} `json:"alerts"`
	}
	if err := json.Unmarshal(metricsRes.Body.Bytes(), &metrics); err != nil {
		t.Fatal(err)
	}
	if metrics.UnpricedCalls < 1 || len(metrics.UnpricedModels) != 1 || metrics.UnpricedModels[0] != "unpriced-m" {
		t.Fatalf("unpriced usage not flagged: %+v", metrics)
	}
	codes := map[string]bool{}
	for _, a := range metrics.Alerts {
		codes[a.Code] = true
	}
	for _, want := range []string{"budget_exhausted", "dropped_live_events", "unpriced_usage"} {
		if !codes[want] {
			t.Fatalf("missing alert %s in %+v", want, metrics.Alerts)
		}
	}

	// Diagnostic replay (GET /trace) returns spans and leaves failed run completely untouched.
	before, _ := storage.GetRun(t.Context(), accepted.RunID)
	traceRes := req(grant.Key, "GET", "/executions/"+accepted.RunID+"/trace", "", 200)
	var page tracePage
	if err := json.Unmarshal(traceRes.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Spans) == 0 {
		t.Fatalf("expected correlated spans in trace response")
	}
	after, _ := storage.GetRun(t.Context(), accepted.RunID)
	if before.Status != after.Status || len(before.Attempts) != len(after.Attempts) {
		t.Fatalf("diagnostic replay mutated run state: before=%+v after=%+v", before.Status, after.Status)
	}
}

