package executor

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/AniruthKarthik/llm-orchestrator/internal/agents"
	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

type retryProvider struct {
	providers.Provider
	calls  atomic.Int32
	status int
}

func (*retryProvider) Name() string                         { return "retry-provider" }
func (*retryProvider) Capabilities() providers.Capabilities { return providers.Capabilities{} }
func (p *retryProvider) Generate(context.Context, providers.GenerateRequest) (*providers.GenerateResponse, error) {
	p.calls.Add(1)
	return nil, &providers.ResponseError{Provider: p.Name(), Status: p.status}
}

func TestAgentRetryBudget(t *testing.T) {
	for _, test := range []struct{ status, calls int }{
		{http.StatusServiceUnavailable, 5},
		{http.StatusUnauthorized, 1},
	} {
		t.Run(http.StatusText(test.status), func(t *testing.T) {
			p := &retryProvider{status: test.status}
			providers.Register(p)
			t.Cleanup(providers.Clear)
			e := newLifecycleExecutor(store.NewMemoryStore(), nil)
			for id := range 5 {
				name := fmt.Sprintf("agent-%d", id)
				err := e.agentRegistry.Register(&agents.Agent{
					ID: name, Name: name, Role: agents.RoleExecutor, Provider: p.Name(), Model: name,
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			task := core.NewTask("task", "workflow", "Task", "", nil, nil)
			task.WithRetryPolicy(core.RetryPolicy{MaxRetries: 2, Strategy: core.RetryStrategyImmediate})
			workflow := testWorkflow(t, "workflow", task)
			var providerErr *providers.ResponseError
			if err := e.Execute(t.Context(), workflow); !errors.As(err, &providerErr) || providerErr.Status != test.status {
				t.Fatalf("unexpected error %v", err)
			}
			if got := int(p.calls.Load()); got != test.calls {
				t.Fatalf("provider called %d times, want %d", got, test.calls)
			}
		})
	}
}
