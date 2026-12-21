package executor

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/observer"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

type decisionBudgetProvider struct {
	decisionFakeProvider
	calls atomic.Int32
}

func (p *decisionBudgetProvider) Generate(_ context.Context, req providers.GenerateRequest) (*providers.GenerateResponse, error) {
	p.calls.Add(1)
	return &providers.GenerateResponse{Model: req.Model, Content: `{"decision":true,"confidence":0.9}`, Usage: providers.TokenUsage{PromptTokens: 9, CompletionTokens: 5, TotalTokens: 14}}, nil
}

func TestDecisionBudgetCoversWorkflowReviewersAndAdHocEvaluations(t *testing.T) {
	ctx := t.Context()
	provider := &decisionBudgetProvider{decisionFakeProvider: decisionFakeProvider{name: "decision-budget"}}
	providers.Register(provider)
	defer providers.Clear()

	newTask := func(id string, spec core.DecisionSpec) *core.Task {
		task := core.NewTask("decision", id, "decision.classify", "", map[string]any{"text": "review me"}, nil)
		task.Provider, task.Model = provider.Name(), "lite-1"
		task.Options = &core.ExecutionOptions{Decision: &spec}
		return task
	}
	setBudget := func(t *testing.T, db store.Store, policy store.BudgetPolicy) {
		t.Helper()
		if _, err := db.SetBudget(ctx, policy); err != nil {
			t.Fatal(err)
		}
	}
	spec := core.DecisionSpec{Kind: "bool"}
	fixture := []LabeledExample{
		{ID: "first", Input: map[string]any{"text": "first"}, Expected: true},
		{ID: "second", Input: map[string]any{"text": "second"}, Expected: true},
	}
	t.Run("workflow token cap denies primary", func(t *testing.T) {
		e, db := newDecisionTestExecutor(t)
		setBudget(t, db, store.BudgetPolicy{MaxTokensPerDay: 1})
		provider.calls.Store(0)
		wf := testWorkflow(t, "decision-token-denied", newTask("decision-token-denied", spec))
		if err := e.Execute(ctx, wf); !errors.Is(err, store.ErrBudgetExhausted) || provider.calls.Load() != 0 {
			t.Fatalf("workflow token cap did not deny the decision: calls=%d error=%v", provider.calls.Load(), err)
		}
	})
	t.Run("each reviewer reserves independently", func(t *testing.T) {
		e, db := newDecisionTestExecutor(t)
		setBudget(t, db, store.BudgetPolicy{MaxSpendUSDMicros: 512})
		e.SetModelPricing(map[string]observer.ModelRate{provider.Name() + "/lite-1": {OutputUSDPerMillion: 1}})
		provider.calls.Store(0)
		withReviewer := spec
		withReviewer.Reviewers = []core.DecisionReviewer{{Provider: provider.Name(), Model: "lite-1"}}
		wf := testWorkflow(t, "decision-review-denied", newTask("decision-review-denied", withReviewer))
		if err := e.Execute(ctx, wf); !errors.Is(err, store.ErrBudgetExhausted) || provider.calls.Load() != 1 {
			t.Fatalf("reviewer escaped the remaining spend cap: calls=%d error=%v", provider.calls.Load(), err)
		}
		summary, err := db.GetBudgetSummary(ctx, time.Now())
		if err != nil || summary.UsedTokens != 14 || summary.UsedUSDMicros != 5 || summary.ReservedTokens != 0 {
			t.Fatalf("primary accounting when reviewer is denied: %+v (%v)", summary, err)
		}
	})
	t.Run("no run identity does not bypass spend cap", func(t *testing.T) {
		e, db := newDecisionTestExecutor(t)
		setBudget(t, db, store.BudgetPolicy{MaxSpendUSDMicros: 512})
		provider.calls.Store(0)
		task := newTask("decision-eval", spec)
		if _, err := e.EvaluateDecisionFixture(ctx, nil, task, spec, fixture); !errors.Is(err, store.ErrBudgetExhausted) || provider.calls.Load() != 0 {
			t.Fatalf("unexpected unpriced evaluation: calls=%d error=%v", provider.calls.Load(), err)
		}
		e.SetModelPricing(map[string]observer.ModelRate{provider.Name() + "/lite-1": {OutputUSDPerMillion: 1}})
		report, err := e.EvaluateDecisionFixture(ctx, nil, task, spec, fixture)
		if !errors.Is(err, store.ErrBudgetExhausted) || provider.calls.Load() != 1 || len(report.Results) != 1 || !report.Results[0].Match {
			t.Fatalf("evaluation did not stop at its first denied call: calls=%d report=%+v error=%v", provider.calls.Load(), report, err)
		}
		summary, err := db.GetBudgetSummary(ctx, time.Now())
		if err != nil || summary.UsedTokens != 14 || summary.UsedUSDMicros != 5 || summary.ReservedUSDMicros != 0 {
			t.Fatalf("ad hoc usage did not settle in the workspace: %+v (%v)", summary, err)
		}
	})
}
