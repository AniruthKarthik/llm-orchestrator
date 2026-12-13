package api

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/observer"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func TestTracePaginationAndAnalytics(t *testing.T) {
	server, s := testServer(t)
	rates, err := observer.ParseModelPricing(`{"fake/model":{"inputUsdPerMillion":2,"outputUsdPerMillion":8}}`)
	if err != nil {
		t.Fatal(err)
	}
	server.modelPricing = rates
	now := time.Now().UTC()
	ctx := context.Background()
	wf := store.WorkflowRecord{ID: "trace-workflow", Name: "Trace workflow", RunID: "trace", Status: "RUNNING", CreatedAt: now, StartedAt: &now}
	task := store.TaskRecord{ID: "work", Name: "Work", WorkflowID: wf.ID, RunID: wf.RunID, Status: "PENDING", CreatedAt: now}
	if err := s.CreateRun(ctx, store.RunRecord{
		ID: "trace", WorkflowID: wf.ID, Status: store.RunQueued, CreatedAt: now, Projected: true,
		Definition: store.Definition{Workflow: wf, Tasks: []store.TaskRecord{task}},
	}, []store.TaskRecord{task}, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.StartRun(ctx, wf, []store.TaskRecord{task}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 103; i++ {
		event := store.EventRecord{ID: fmt.Sprintf("trace-%03d", i), RunID: wf.RunID, WorkflowID: wf.ID, TaskID: "work", Type: "Stage", Timestamp: now}
		if i == 2 || i == 102 {
			event.Type = "TASK_TOKEN_USAGE"
			event.Payload = map[string]any{"provider": "fake", "model": "model", "prompt_tokens": 1000, "completion_tokens": 200, "latency_ms": float64(i)}
			if i == 102 {
				event.Payload["model"] = "unpriced"
			}
		}
		if err := s.SaveEvent(t.Context(), event); err != nil {
			t.Fatal(err)
		}
	}
	finish := now.Add(time.Second)
	wf.Status, wf.FinishedAt = "COMPLETED", &finish
	if err := s.FinishRun(ctx, wf, store.RunCompleted, ""); err != nil {
		t.Fatal(err)
	}
	handler := server.Routes()
	path := "/api/v1/executions/trace/trace"
	response := sendRequest(t, handler, "GET", path, "", 200)
	var first tracePage
	if err := json.Unmarshal(response.Body.Bytes(), &first); err != nil {
		t.Fatal(err)
	}
	if first.Execution == nil || first.Analytics == nil || len(first.Events) != 100 || first.Next == "" {
		t.Fatal("missing first trace page or analytics")
	}
	analytics := first.Analytics
	if analytics.EstimatedUSD == nil || math.Abs(*analytics.EstimatedUSD-0.0036) > 1e-9 || analytics.UnpricedCalls != 1 ||
		analytics.PricedCalls != 1 || len(analytics.Models) != 2 || analytics.Models[0].P95MS == nil || *analytics.Models[0].P95MS != 2 ||
		analytics.DurationMS == nil || *analytics.DurationMS != 1000 {
		t.Fatalf("unexpected analytics %+v", analytics)
	}
	response = sendRequest(t, handler, "GET", path+"?after="+first.Next, "", 200)
	var next tracePage
	if err := json.Unmarshal(response.Body.Bytes(), &next); err != nil {
		t.Fatal(err)
	}
	if next.Execution != nil || next.Analytics != nil || len(next.Events) != 5 || next.Next != "" {
		t.Fatalf("unexpected next trace page %+v", next)
	}
	seen := map[string]bool{}
	for _, event := range append(first.Events, next.Events...) {
		if seen[event.ID] {
			t.Fatalf("duplicate event %s", event.ID)
		}
		seen[event.ID] = true
	}
	runs, err := s.ListRuns(ctx, wf.ID, "", 10)
	if err != nil || len(runs) != 1 || runs[0].Status != store.RunCompleted {
		t.Fatalf("trace replay changed stored runs %+v: %v", runs, err)
	}
}

func TestPricingRequiresExplicitRates(t *testing.T) {
	if _, err := observer.ParseModelPricing(`{"provider/model":{"inputUsdPerMillion":0}}`); err == nil {
		t.Fatal("missing output rate was treated as free")
	}
}
