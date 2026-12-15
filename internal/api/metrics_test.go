package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func TestMetricsCountsDurableUsageOnce(t *testing.T) {
	server, storage := testServer(t)
	run := store.RunRecord{
		ID: "run", WorkflowID: "workflow", Status: store.RunQueued,
		Definition: store.Definition{Workflow: store.WorkflowRecord{ID: "workflow"}},
	}
	if err := storage.CreateRun(t.Context(), run, nil, nil); err != nil {
		t.Fatal(err)
	}
	event := store.EventRecord{
		ID: "usage", RunID: run.ID, WorkflowID: run.WorkflowID, Type: "TASK_TOKEN_USAGE",
		Payload: map[string]any{"model": "model", "prompt_tokens": 2, "completion_tokens": 3, "total_tokens": 5},
	}
	for range 2 {
		if err := storage.SaveEvent(t.Context(), event); err != nil {
			t.Fatal(err)
		}
	}
	response := sendRequest(t, server.Routes(), http.MethodGet, "/api/v1/metrics", "", http.StatusOK)
	var result struct {
		TokenUsage struct {
			TotalTokens int64               `json:"totalTokens"`
			ByModel     []store.TokenTotals `json:"byModel"`
		} `json:"tokenUsage"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	usage := result.TokenUsage
	if usage.TotalTokens != 5 || len(usage.ByModel) != 1 || usage.ByModel[0].TotalTokens != usage.TotalTokens {
		t.Fatalf("unexpected token usage: %+v", usage)
	}
}
