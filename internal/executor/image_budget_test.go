package executor

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/observer"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

type imageBudgetProvider struct {
	fakeImageGenProvider
	calls atomic.Int32
}

func (p *imageBudgetProvider) GenerateImage(ctx context.Context, req providers.ImageGenerateRequest) (*providers.ImageGenerateResponse, error) {
	p.calls.Add(1)
	if req.Prompt == "Rejected" {
		return nil, &providers.ResponseError{Provider: p.Name(), Status: http.StatusBadRequest}
	}
	resp, err := p.fakeImageGenProvider.GenerateImage(ctx, req)
	switch req.Prompt {
	case "Reported usage":
		resp.Usage = providers.TokenUsage{PromptTokens: 3, CompletionTokens: 15, TotalTokens: 18}
	case "Invalid image":
		resp.Data = []byte("invalid PNG")
	}
	return resp, err
}

func TestImageGenerationWorkspaceBudgets(t *testing.T) {
	ctx := t.Context()
	provider := &imageBudgetProvider{fakeImageGenProvider: fakeImageGenProvider{fakeMediaProvider: &fakeMediaProvider{
		name: "image-budget", caps: providers.Capabilities{SupportsImageGeneration: true},
		genBytes: makeTestPNG(t, 12, 16), genMIME: "image/png",
	}}}
	providers.Register(provider)
	defer providers.Clear()

	run := func(t *testing.T, e *Executor, id, prompt string) (*core.Workflow, error) {
		t.Helper()
		task := core.NewTask("image", id, "image.generate", "", map[string]any{
			"provider": provider.Name(), "model": "image-1", "prompt": prompt,
		}, nil)
		wf := testWorkflow(t, id, task)
		return wf, e.Execute(ctx, wf)
	}
	t.Run("caps deny unmetered image calls", func(t *testing.T) {
		for _, policy := range []store.BudgetPolicy{{MaxTokensPerDay: 5000}, {MaxSpendUSDMicros: 500}} {
			db := store.NewMemoryStore()
			e := newLifecycleExecutor(db, nil)
			e.SetModelPricing(map[string]observer.ModelRate{provider.Name() + "/image-1": {InputUSDPerMillion: 1, OutputUSDPerMillion: 2}})
			if _, err := db.SetBudget(ctx, policy); err != nil {
				t.Fatal(err)
			}
			provider.calls.Store(0)
			if _, err := run(t, e, "image-denied", "A small diagram"); !errors.Is(err, store.ErrBudgetExhausted) || errors.Is(err, store.ErrEffectUncertain) || provider.calls.Load() != 0 {
				t.Fatalf("unmetered image reached provider: calls=%d error=%v", provider.calls.Load(), err)
			}
		}
	})
	t.Run("uncapped image calls retain unpriced evidence", func(t *testing.T) {
		db := store.NewMemoryStore()
		e := newLifecycleExecutor(db, nil)
		if _, err := run(t, e, "image-uncapped", "A small diagram"); err != nil {
			t.Fatal(err)
		}
		summary, err := db.GetBudgetSummary(ctx, time.Now())
		if err != nil || summary.UnpricedCalls != 1 || summary.ReservedUSDMicros != 0 {
			t.Fatalf("uncapped image call not accounted: %+v (%v)", summary, err)
		}
	})
	t.Run("configured reservation settles usage and exposes spend", func(t *testing.T) {
		db := store.NewMemoryStore()
		e := newLifecycleExecutor(db, nil)
		rates, err := observer.ParseModelPricing(`{"image-budget/image-1":{"image":{"usdMicrosPerRequest":250,"maxTokens":50}}}`)
		if err != nil {
			t.Fatal(err)
		}
		e.SetModelPricing(rates)
		if _, priced := e.textModelRate(provider.Name(), "image-1"); priced {
			t.Fatal("image-only prices also priced text generation")
		}
		if _, err := db.SetBudget(ctx, store.BudgetPolicy{MaxTokensPerDay: 100, MaxSpendUSDMicros: 300}); err != nil {
			t.Fatal(err)
		}
		provider.calls.Store(0)
		if _, err := run(t, e, "image-rejected", "Rejected"); !errors.Is(err, ErrNotApplied) {
			t.Fatalf("expected known provider rejection, got %v", err)
		}
		wf, err := run(t, e, "image-priced", "Reported usage")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := run(t, e, "image-spend-denied", "A small diagram"); !errors.Is(err, store.ErrBudgetExhausted) || provider.calls.Load() != 2 {
			t.Fatalf("the configured image cost was not enforced: calls=%d error=%v", provider.calls.Load(), err)
		}
		summary, err := db.GetBudgetSummary(ctx, time.Now())
		if err != nil || summary.UsedTokens != 18 || summary.UsedUSDMicros != 250 || summary.ReservedUSDMicros != 0 || summary.UnpricedCalls != 0 {
			t.Fatalf("incorrect image budget after known rejection and paid request: %+v (%v)", summary, err)
		}
		entries, err := db.ReadTrace(ctx, wf.RunID, "", 10, true)
		if err != nil {
			t.Fatal(err)
		}
		analytics := observer.ModelUsage(store.RunDetail{}, entries, nil)
		if analytics.PricedCalls != 1 || analytics.EstimatedUSD == nil || *analytics.EstimatedUSD != 0.00025 {
			t.Fatalf("image charge missing from run analytics: %+v", analytics)
		}

		if _, err := db.SetBudget(ctx, store.BudgetPolicy{MaxTokensPerDay: 100, MaxSpendUSDMicros: 600}); err != nil {
			t.Fatal(err)
		}
		if _, err := run(t, e, "image-invalid", "Invalid image"); !errors.Is(err, store.ErrEffectUncertain) {
			t.Fatalf("malformed provider result must remain uncertain, got %v", err)
		}
		summary, err = db.GetBudgetSummary(ctx, time.Now())
		if err != nil || summary.UsedTokens != 68 || summary.UsedUSDMicros != 500 || summary.ReservedTokens != 0 {
			t.Fatalf("image without usable metadata did not keep its reservation estimate: %+v (%v)", summary, err)
		}
	})
}
