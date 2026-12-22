package executor

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/observer"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
	"github.com/jackc/pgx/v5"
)

type textUsageProvider struct {
	providers.Provider
	response *providers.GenerateResponse
	err      error
	calls    atomic.Int32
}

func (*textUsageProvider) Name() string                         { return "text-usage-fixture" }
func (*textUsageProvider) Capabilities() providers.Capabilities { return providers.Capabilities{} }

func (p *textUsageProvider) Generate(context.Context, providers.GenerateRequest) (*providers.GenerateResponse, error) {
	p.calls.Add(1)
	return p.response, p.err
}

type failingTextSettlement struct{ store.Store }

func (s failingTextSettlement) SettleUsage(context.Context, string, int64, int64, bool) error {
	return store.ErrUnavailable
}

func newExecutorPostgresTestStore(t *testing.T) *store.PostgresStore {
	t.Helper()
	raw := os.Getenv("TEST_DB_URL")
	if raw == "" {
		t.Skip("TEST_DB_URL is required for PostgreSQL")
	}
	dsn, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := pgx.Connect(t.Context(), raw)
	if err != nil {
		t.Fatal(err)
	}
	schema := "orch_exec_" + strings.ToLower(rand.Text())
	schemaSQL := pgx.Identifier{schema}.Sanitize()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := admin.Exec(ctx, "DROP SCHEMA IF EXISTS "+schemaSQL+" CASCADE"); err != nil {
			t.Error(err)
		}
		if err := admin.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	if _, err := admin.Exec(t.Context(), "CREATE SCHEMA "+schemaSQL); err != nil {
		t.Fatal(err)
	}
	query := dsn.Query()
	query.Set("search_path", schema)
	dsn.RawQuery = query.Encode()
	db, err := store.NewPostgresStore(t.Context(), dsn.String(), "../../migrations")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	release, err := db.AcquireExecutionOwner(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	return db
}

func TestTextBudgetKeepsAmbiguousCharges(t *testing.T) {
	reported := &providers.GenerateResponse{
		Content: "completed",
		Usage:   providers.TokenUsage{PromptTokens: 2, CompletionTokens: 3, TotalTokens: 5},
	}
	missing := &providers.GenerateResponse{Content: "completed"}
	partial := &providers.GenerateResponse{Content: "completed", Usage: providers.TokenUsage{PromptTokens: 2}}
	totalOnly := &providers.GenerateResponse{Content: "completed", Usage: providers.TokenUsage{TotalTokens: 6}}
	for _, backend := range []struct {
		name string
		open func(*testing.T) store.Store
	}{
		{"memory", func(*testing.T) store.Store { return store.NewMemoryStore() }},
		{"postgres", func(t *testing.T) store.Store { return newExecutorPostgresTestStore(t) }},
	} {
		t.Run(backend.name, func(t *testing.T) {
			for _, test := range []struct {
				name            string
				response        *providers.GenerateResponse
				status          int
				estimate        bool
				settlementFails bool
				tokens, micros  int64
			}{
				{name: "reported", response: reported, tokens: 5, micros: 19},
				{name: "total only", response: totalOnly, tokens: 6, micros: 30},
				{name: "missing", response: missing, estimate: true},
				{name: "partial", response: partial, estimate: true},
				{name: "error with reported usage", status: http.StatusBadGateway, response: reported, tokens: 5, micros: 19},
				{name: "empty response", estimate: true},
				{name: "ambiguous provider error", status: http.StatusBadGateway, estimate: true},
				{name: "definitive rejection", status: http.StatusUnauthorized},
				{name: "settlement unavailable", response: reported, settlementFails: true},
			} {
				t.Run(test.name, func(t *testing.T) {
					db := backend.open(t)
					st := db
					if test.settlementFails {
						st = failingTextSettlement{Store: db}
					}
					provider := &textUsageProvider{response: test.response}
					if test.status != 0 {
						provider.err = &providers.ResponseError{Provider: provider.Name(), Status: test.status}
					}
					providers.Register(provider)
					t.Cleanup(providers.Clear)
					exec := newLifecycleExecutor(st, nil)
					exec.SetModelPricing(map[string]observer.ModelRate{
						provider.Name() + "/m1": {InputUSDPerMillion: 2, OutputUSDPerMillion: 5},
					})
					task := core.NewTask("task", "wf", "Metered call", "", map[string]any{"prompt": "hello"}, nil)
					task.Provider, task.Model = provider.Name(), "m1"
					if test.settlementFails {
						task.WithRetryPolicy(core.RetryPolicy{MaxRetries: 2})
						task.WithFailurePolicy(core.FailurePolicyContinueOnFailure)
					}
					err := exec.Execute(t.Context(), testWorkflow(t, "wf", task))
					wantError := test.response == nil || test.status != 0 || test.settlementFails
					if (err != nil) != wantError {
						t.Errorf("run error = %v, want error: %v", err, wantError)
					}
					if provider.calls.Load() != 1 {
						t.Errorf("provider calls = %d, want 1", provider.calls.Load())
					}

					summary, summaryErr := db.GetBudgetSummary(t.Context(), time.Now())
					if summaryErr != nil {
						t.Fatal(summaryErr)
					}
					switch {
					case test.settlementFails:
						if !errors.Is(err, store.ErrUnavailable) || summary.ReservedTokens == 0 || summary.UsedTokens != 0 {
							t.Errorf("settlement failure lost its reservation: error %v, summary %+v", err, summary)
						}
					case test.estimate:
						if summary.UsedTokens <= 2 || summary.UsedUSDMicros <= 0 || summary.ReservedTokens != 0 {
							t.Errorf("expected a settled estimate, got %+v", summary)
						}
					default:
						if summary.UsedTokens != test.tokens || summary.UsedUSDMicros != test.micros || summary.ReservedTokens != 0 {
							t.Errorf("unexpected usage: %+v, want %d tokens and %d micros", summary, test.tokens, test.micros)
						}
					}
				})
			}
		})
	}
}
