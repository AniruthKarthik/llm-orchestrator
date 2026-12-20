package executor

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/observer"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

type throttledFakeProvider struct{ calls int }

func (p *throttledFakeProvider) Name() string { return "f07-throttled" }
func (p *throttledFakeProvider) Capabilities() providers.Capabilities {
	return providers.Capabilities{}
}
func (p *throttledFakeProvider) Generate(context.Context, providers.GenerateRequest) (*providers.GenerateResponse, error) {
	p.calls++
	if p.calls <= 3 {
		return nil, &providers.ResponseError{Provider: "f07-throttled", Status: http.StatusTooManyRequests}
	}
	return &providers.GenerateResponse{
		Model:   "m1",
		Content: `{"response":"ok"}`,
		Usage:   providers.TokenUsage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15},
	}, nil
}
func (p *throttledFakeProvider) GenerateStream(context.Context, providers.GenerateRequest) (<-chan providers.StreamChunk, error) {
	return nil, errors.New("unsupported")
}
func (p *throttledFakeProvider) ListModels(context.Context) ([]string, error) {
	return []string{"m1"}, nil
}

func TestRateSpikeStuckRunSpansAndBudgetExhaustion(t *testing.T) {
	provider := &throttledFakeProvider{}
	providers.Register(provider)
	defer providers.Clear()

	ctx := t.Context()
	db := store.NewMemoryStore()
	e := newLifecycleExecutor(db, nil)
	e.SetModelPricing(map[string]observer.ModelRate{
		"f07-throttled/m1": {InputUSDPerMillion: 10, OutputUSDPerMillion: 20},
	})

	// 1. Three 429 responses trigger provider_rate_spike alert, then call succeeds and records correlated spans.
	task := core.NewTask("t1", "wf-rate", "Call LLM", "", map[string]any{"prompt": "hi"}, nil)
	task.Provider, task.Model = "f07-throttled", "m1"
	task.WithRetryPolicy(core.RetryPolicy{MaxRetries: 3, Strategy: core.RetryStrategyImmediate})
	wf := testWorkflow(t, "wf-rate", task)
	if err := e.Execute(WithActor(ctx, "operator-alice"), wf); err != nil {
		t.Fatalf("expected eventual success after retries: %v", err)
	}
	alerts := e.Alerts().Snapshot(time.Now().UTC(), 0, 0, 0)
	foundRate := false
	for _, a := range alerts {
		if a.Code == observer.AlertProviderRateSpike {
			foundRate = true
		}
	}
	if !foundRate {
		t.Fatalf("expected provider_rate_spike alert, got %+v", alerts)
	}
	recorder := e.Tracer().(*observer.SpanRecorder)
	spans := recorder.ListByRun(wf.RunID)
	if len(spans) < 2 {
		t.Fatalf("expected run + task spans, got %+v", spans)
	}
	foundActor := false
	for _, sp := range spans {
		if sp.Attributes["actor"] == "operator-alice" && sp.Attributes["workspace_id"] == db.WorkspaceID() {
			foundActor = true
		}
	}
	if !foundActor {
		t.Fatalf("spans missing correlation attributes: %+v", spans)
	}

	// 2. Budget exhaustion fails run and records BUDGET_EXHAUSTED event + alert.
	if _, err := db.SetBudget(ctx, store.BudgetPolicy{MaxTokensPerDay: 5, UpdatedBy: "owner"}); err != nil {
		t.Fatal(err)
	}
	t2 := core.NewTask("t2", "wf-budget", "Call LLM", "", map[string]any{"prompt": "hello"}, nil)
	t2.Provider, t2.Model = "f07-throttled", "m1"
	wfBudget := testWorkflow(t, "wf-budget", t2)
	err := e.Execute(WithActor(ctx, "operator-alice"), wfBudget)
	if !errors.Is(err, store.ErrBudgetExhausted) {
		t.Fatalf("expected ErrBudgetExhausted, got %v", err)
	}
	evts, _ := db.ListRunEvents(ctx, wfBudget.RunID, 50)
	sawBudgetEvent := false
	for _, ev := range evts {
		if ev.Type == "BUDGET_EXHAUSTED" && ev.Payload["actor"] == "operator-alice" {
			sawBudgetEvent = true
		}
	}
	if !sawBudgetEvent {
		t.Fatalf("expected BUDGET_EXHAUSTED event with actor, got %+v", evts)
	}

	// 3. Stuck run detection records stuck_run alert.
	past := time.Now().UTC().Add(-2 * time.Minute)
	if err := db.SaveWorkflow(ctx, store.WorkflowRecord{ID: "wf-stuck", Name: "Stuck", Status: "RUNNING", CreatedAt: past}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveTask(ctx, store.TaskRecord{ID: "t-stuck", WorkflowID: "wf-stuck", Name: "Slow", Status: "RUNNING", StartedAt: &past, Timeout: 10 * time.Second}); err != nil {
		t.Fatal(err)
	}
	sup := NewSupervisor(db, e, time.Minute)
	if err := sup.checkStuckTasks(ctx); err != nil {
		t.Fatal(err)
	}
	foundStuck, foundBudget := false, false
	for _, a := range e.Alerts().Snapshot(time.Now().UTC(), 0, 0, 0) {
		if a.Code == observer.AlertStuckRun {
			foundStuck = true
		}
		if a.Code == observer.AlertBudgetExhausted {
			foundBudget = true
		}
	}
	if !foundStuck || !foundBudget {
		t.Fatalf("missing stuck/budget alerts: stuck=%v budget=%v", foundStuck, foundBudget)
	}
}
