package executor

import (
	"context"
	"crypto/rand"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/agents"
	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
	"github.com/jackc/pgx/v5"
)

type coordExecFakeProvider struct {
	tokens int
}

func (p *coordExecFakeProvider) Name() string { return "coord-pg-fake" }
func (p *coordExecFakeProvider) Capabilities() providers.Capabilities {
	return providers.Capabilities{}
}
func (p *coordExecFakeProvider) ListModels(context.Context) ([]string, error) {
	return []string{"m1"}, nil
}
func (p *coordExecFakeProvider) GenerateStream(context.Context, providers.GenerateRequest) (<-chan providers.StreamChunk, error) {
	return nil, nil
}
func (p *coordExecFakeProvider) Generate(_ context.Context, req providers.GenerateRequest) (*providers.GenerateResponse, error) {
	return &providers.GenerateResponse{
		Model:   req.Model,
		Content: `{"ok":true}`,
		Usage:   providers.TokenUsage{PromptTokens: p.tokens / 2, CompletionTokens: p.tokens / 2, TotalTokens: p.tokens},
	}, nil
}

func TestGoalCoordinationPostgresEndToEnd(t *testing.T) {
	baseURL := os.Getenv("TEST_DB_URL")
	if baseURL == "" {
		t.Skip("TEST_DB_URL is required for PostgreSQL coordinator test")
	}
	ctx := t.Context()
	dsn, err := url.Parse(baseURL)
	if err != nil {
		t.Fatal(err)
	}
	schema := "orch_goal_" + strings.ToLower(rand.Text())
	admin, err := pgx.Connect(ctx, baseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+pgx.Identifier{schema}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+pgx.Identifier{schema}.Sanitize()+" CASCADE")
	})
	q := dsn.Query()
	q.Set("search_path", schema)
	dsn.RawQuery = q.Encode()

	pg, err := store.NewPostgresStore(ctx, dsn.String(), "../../migrations")
	if err != nil {
		t.Fatal(err)
	}
	release, err := pg.AcquireExecutionOwner(ctx)
	if err != nil {
		pg.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { release(); pg.Close() })

	providers.Register(&coordExecFakeProvider{tokens: 60})
	defer providers.Clear()

	for _, pair := range [][2]string{{"pg-spec-a", "pg.alpha"}, {"pg-spec-b", "pg.beta"}} {
		if _, err := pg.SaveAgentVersion(ctx, core.AgentSpec{
			ID: pair[0], Name: pair[0], Role: "EXECUTOR",
			Provider: "coord-pg-fake", Model: "m1", Capabilities: []string{pair[1]},
		}, "builder"); err != nil {
			t.Fatal(err)
		}
		if _, err := pg.PublishAgentVersion(ctx, pair[0], 1); err != nil {
			t.Fatal(err)
		}
	}

	exec := NewExecutor(NewWorkerRegistry(), agents.NewAgentRegistry(), core.NewMemoryRegistry(), core.NewToolRegistry(), core.NewToolPolicy(), events.NewEventBus(32), pg)
	plan, err := exec.StartGoal(WithActor(ctx, "op-pg"), GoalRequest{
		Goal:                 "coordinate pg.alpha and pg.beta",
		RequiredCapabilities: []string{"pg.alpha", "pg.beta"},
		MaxTokens:            100,
		FailurePolicy:        core.FailurePolicyContinueOnFailure,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Selections) != 2 {
		t.Fatalf("expected 2 selections, got %+v", plan.Selections)
	}

	deadline := time.Now().Add(5 * time.Second)
	var parent store.RunDetail
	for time.Now().Before(deadline) {
		parent, err = pg.GetRun(ctx, plan.RunID)
		if err != nil {
			t.Fatal(err)
		}
		if parent.Status != store.RunQueued && parent.Status != store.RunRunning {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if parent.Status != store.RunCompleted {
		t.Fatalf("expected parent COMPLETED on partial budget failure, got %+v", parent.RunRecord)
	}
	if len(parent.Artifacts) != 1 {
		t.Fatalf("expected 1 merged artifact, got %d", len(parent.Artifacts))
	}
	handoffs, err := pg.ListHandoffs(ctx, plan.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if len(handoffs) != 2 {
		t.Fatalf("expected 2 handoffs, got %d", len(handoffs))
	}
	var completed, budgetFailed int
	for _, hf := range handoffs {
		child, err := pg.GetRun(ctx, hf.ChildRunID)
		if err != nil {
			t.Fatalf("child run %s missing: %v", hf.ChildRunID, err)
		}
		if child.ParentID != plan.RunID || child.WorkflowID != plan.WorkflowID {
			t.Fatalf("unexpected child lineage: %+v", child.RunRecord)
		}
		switch hf.Status {
		case store.HandoffCompleted:
			completed++
		case store.HandoffFailed:
			if strings.Contains(hf.Error, "budget") && child.Status == store.RunFailed {
				budgetFailed++
			}
		default:
			t.Fatalf("unexpected handoff %+v", hf)
		}
	}
	if completed != 1 || budgetFailed != 1 {
		t.Fatalf("expected 1 completed and 1 budget-failed handoff on Postgres, got completed=%d budgetFailed=%d (%+v)", completed, budgetFailed, handoffs)
	}

	// Verify trace contains HANDOFF_RECORDED events.
	trace, err := pg.ReadTrace(ctx, plan.RunID, "", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	var sawHandoffEvent bool
	for _, ev := range trace {
		if ev.Type == string(events.HandoffRecorded) {
			sawHandoffEvent = true
			break
		}
	}
	if !sawHandoffEvent {
		t.Fatalf("expected HANDOFF_RECORDED in Postgres trace, got %d events", len(trace))
	}
	_ = fmt.Sprintf("%s", plan.RunID)
}

