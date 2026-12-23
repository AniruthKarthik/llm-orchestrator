package executor

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/agents"
	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

type fakeGoalPlanner struct {
	steps []GoalPlanStep
	err   error
}

func (f fakeGoalPlanner) Plan(context.Context, GoalPlannerRequest) ([]GoalPlanStep, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.steps, nil
}

type fakeSpecialistProvider struct {
	name   string
	mu     sync.Mutex
	seen   []string
	failOn string
	usage  providers.TokenUsage
}

func (p *fakeSpecialistProvider) Name() string { return p.name }
func (p *fakeSpecialistProvider) Capabilities() providers.Capabilities {
	return providers.Capabilities{}
}
func (p *fakeSpecialistProvider) ListModels(context.Context) ([]string, error) {
	return []string{"spec-1"}, nil
}
func (p *fakeSpecialistProvider) GenerateStream(context.Context, providers.GenerateRequest) (<-chan providers.StreamChunk, error) {
	return nil, nil
}
func (p *fakeSpecialistProvider) Generate(_ context.Context, req providers.GenerateRequest) (*providers.GenerateResponse, error) {
	joined := ""
	for _, m := range req.Messages {
		joined += m.Content + "\n"
	}
	p.mu.Lock()
	p.seen = append(p.seen, joined)
	failOn := p.failOn
	usage := p.usage
	p.mu.Unlock()
	if failOn != "" && strings.Contains(joined, failOn) {
		return nil, errors.New("specialist boom")
	}
	return &providers.GenerateResponse{
		Model:   req.Model,
		Content: "ok-from-specialist",
		Usage:   usage,
	}, nil
}

func seedPublishedSpecialists(t *testing.T, s store.Store, provName string, count int) {
	t.Helper()
	ctx := t.Context()
	for i := 1; i <= count; i++ {
		id := fmt.Sprintf("spec-%02d", i)
		spec := core.AgentSpec{
			ID:           id,
			Name:         fmt.Sprintf("Specialist %d", i),
			Description:  "Test specialist",
			Role:         "EXECUTOR",
			SystemPrompt: "Be helpful.",
			Model:        "spec-1",
			Provider:     provName,
			Capabilities: []string{fmt.Sprintf("cap-%02d", i)},
		}
		if _, err := s.SaveAgentVersion(ctx, spec, "owner"); err != nil {
			t.Fatal(err)
		}
		if _, err := s.PublishAgentVersion(ctx, id, 1); err != nil {
			t.Fatal(err)
		}
	}
}

func waitForGoalDone(t *testing.T, s store.Store, runID string) store.RunDetail {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		run, err := s.GetRun(t.Context(), runID)
		if err == nil && (run.Status == store.RunCompleted || run.Status == store.RunFailed || run.Status == store.RunCanceled) {
			return run
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("goal run %s did not reach terminal state in time", runID)
	return store.RunDetail{}
}

func TestPlannerSequentialParallelWavesAcross40PlusSpecialists(t *testing.T) {
	prov := &fakeSpecialistProvider{name: "planner-spec-45"}
	providers.Register(prov)
	defer providers.Clear()

	s := store.NewMemoryStore()
	seedPublishedSpecialists(t, s, prov.Name(), 45)
	e := NewExecutor(NewWorkerRegistry(), agents.NewAgentRegistry(), core.NewMemoryRegistry(), core.NewToolRegistry(), core.NewToolPolicy(), events.NewEventBus(64), s)
	e.SetGoalPlanner(fakeGoalPlanner{
		steps: []GoalPlanStep{
			{ID: "gather-a", AgentID: "spec-01", Capability: "cap-01", Prompt: "Gather finance"},
			{ID: "gather-b", AgentID: "spec-45", Capability: "cap-45", Prompt: "Gather legal"},
			{ID: "synthesize", AgentID: "spec-20", Capability: "cap-20", Prompt: "Combine findings", DependsOn: []string{"gather-a", "gather-b"}},
		},
	})

	plan, err := e.StartGoal(t.Context(), GoalRequest{Goal: "Quarterly review", MaxTasks: 40, UsePlanner: true})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Planner != "llm" || len(plan.Selections) != 3 {
		t.Fatalf("unexpected plan: %+v", plan)
	}
	run := waitForGoalDone(t, s, plan.RunID)
	if run.Status != store.RunCompleted {
		t.Fatalf("expected COMPLETED, got %s (%s)", run.Status, run.Error)
	}
	if run.Definition.GoalPlan == nil || run.Definition.GoalPlan.Planner != "llm" || len(run.Definition.GoalPlan.PlanSteps) != 3 {
		t.Fatalf("GoalPlanSnapshot missing persisted planSteps: %+v", run.Definition.GoalPlan)
	}
	// Verify downstream synthesize step received upstream context handoff.
	prov.mu.Lock()
	sawHandoff := false
	for _, msg := range prov.seen {
		if strings.Contains(msg, "Combine findings") && strings.Contains(msg, "Upstream context:") && strings.Contains(msg, "gather-a") && strings.Contains(msg, "gather-b") {
			sawHandoff = true
		}
	}
	prov.mu.Unlock()
	if !sawHandoff {
		t.Fatal("downstream step did not receive upstream context handoff")
	}
}

func TestPlannerSafetyRailsCycleSelfDelegationAndUnknownAgent(t *testing.T) {
	s := store.NewMemoryStore()
	seedPublishedSpecialists(t, s, "unused-prov", 3)
	published, err := s.ListAgentVersions(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name  string
		steps []GoalPlanStep
		max   int
	}{
		{"cycle", []GoalPlanStep{{ID: "a", AgentID: "spec-01", DependsOn: []string{"b"}}, {ID: "b", AgentID: "spec-02", DependsOn: []string{"a"}}}, 10},
		{"self dependency", []GoalPlanStep{{ID: "a", AgentID: "spec-01", DependsOn: []string{"a"}}}, 10},
		{"self delegation coordinator", []GoalPlanStep{{ID: "a", AgentID: "coordinator"}}, 10},
		{"unknown agent", []GoalPlanStep{{ID: "a", AgentID: "ghost"}}, 10},
		{"exceeds maxTasks", []GoalPlanStep{{ID: "a", AgentID: "spec-01"}, {ID: "b", AgentID: "spec-02"}}, 1},
	}
	for _, tc := range cases {
		if _, _, err := ValidateAndWaveGoalPlan(tc.steps, published, tc.max); err == nil {
			t.Fatalf("expected error for %s", tc.name)
		}
	}
}

func TestPlannerApprovalPausingFailedChildAndBudgetExhaustion(t *testing.T) {
	prov := &fakeSpecialistProvider{name: "planner-guard", failOn: "FAIL_ME"}
	providers.Register(prov)
	defer providers.Clear()

	s := store.NewMemoryStore()
	seedPublishedSpecialists(t, s, prov.Name(), 4)
	e := NewExecutor(NewWorkerRegistry(), agents.NewAgentRegistry(), core.NewMemoryRegistry(), core.NewToolRegistry(), core.NewToolPolicy(), events.NewEventBus(64), s)

	// Approval-gated step pauses cleanly without canceling unrelated sibling; downstream dependent skips.
	e.SetGoalPlanner(fakeGoalPlanner{
		steps: []GoalPlanStep{
			{ID: "safe-sibling", AgentID: "spec-01", Capability: "cap-01", Prompt: "Read metrics"},
			{ID: "write-gate", AgentID: "spec-02", Capability: "cap-02", Prompt: "Send invoice", RequiresApproval: true},
			{ID: "after-gate", AgentID: "spec-03", Capability: "cap-03", Prompt: "Confirm sent", DependsOn: []string{"write-gate"}},
		},
	})
	plan, err := e.StartGoal(t.Context(), GoalRequest{Goal: "Close month", UsePlanner: true})
	if err != nil {
		t.Fatal(err)
	}
	run := waitForGoalDone(t, s, plan.RunID)
	if run.Status != store.RunCompleted {
		t.Fatalf("expected COMPLETED with pending approval + completed sibling, got %s (%s)", run.Status, run.Error)
	}
	art := run.Artifacts[0].Data.(map[string]any)
	merged := art["merged"].(map[string]any)
	if _, ok := merged["safe-sibling"].(map[string]any)["error"]; ok {
		t.Fatalf("unrelated sibling was disrupted: %+v", merged)
	}
	pending, _ := art["pendingApprovals"].([]any)
	if len(pending) != 1 || pending[0] != "write-gate" {
		t.Fatalf("expected pending approval on write-gate, got %+v", art)
	}
	if _, hasErr := merged["after-gate"].(map[string]any)["error"]; !hasErr {
		t.Fatalf("expected dependent step after-gate to be skipped/blocked, got %+v", merged)
	}

	// Failed child step with continue_on_failure keeps sibling success.
	e.SetGoalPlanner(fakeGoalPlanner{
		steps: []GoalPlanStep{
			{ID: "ok-step", AgentID: "spec-01", Capability: "cap-01", Prompt: "Normal work"},
			{ID: "bad-step", AgentID: "spec-02", Capability: "cap-02", Prompt: "FAIL_ME now"},
		},
	})
	fPlan, err := e.StartGoal(t.Context(), GoalRequest{Goal: "Partial test", UsePlanner: true, FailurePolicy: core.FailurePolicyContinueOnFailure})
	if err != nil {
		t.Fatal(err)
	}
	fRun := waitForGoalDone(t, s, fPlan.RunID)
	fArt := fRun.Artifacts[0].Data.(map[string]any)
	if fRun.Status != store.RunCompleted || fArt["partialFailure"] != true {
		t.Fatalf("expected partial failure completed run, got %s %+v", fRun.Status, fArt)
	}

	// Token budget exhaustion fails child when maxTokens is tiny.
	e.SetGoalPlanner(fakeGoalPlanner{
		steps: []GoalPlanStep{{ID: "budget-step", AgentID: "spec-01", Capability: "cap-01", Prompt: "Expensive prompt"}},
	})
	bPlan, err := e.StartGoal(t.Context(), GoalRequest{Goal: "Budget test", UsePlanner: true, MaxTokens: 5})
	if err != nil {
		t.Fatal(err)
	}
	bRun := waitForGoalDone(t, s, bPlan.RunID)
	if bRun.Status != store.RunFailed || !strings.Contains(strings.ToLower(bRun.Error), "budget") {
		t.Fatalf("expected budget exhaustion failure, got %s (%s)", bRun.Status, bRun.Error)
	}
}

func TestExplicitGoalPlannerUnavailableDoesNotEnroll(t *testing.T) {
	provider := &fakeSpecialistProvider{name: "planner-unavailable-specialist"}
	providers.Register(provider)
	t.Cleanup(providers.Clear)
	s := store.NewMemoryStore()
	seedPublishedSpecialists(t, s, provider.Name(), 1)
	bus := events.NewEventBus(1)
	e := NewExecutor(NewWorkerRegistry(), agents.NewAgentRegistry(), core.NewMemoryRegistry(), core.NewToolRegistry(), core.NewToolPolicy(), bus, s)
	t.Cleanup(func() {
		e.StopAdmission()
		if err := e.Wait(context.Background()); err != nil {
			t.Error(err)
		}
		if err := bus.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})

	plan, err := e.StartGoal(t.Context(), GoalRequest{Goal: "Do cap-01", UsePlanner: true})
	if err == nil || !strings.Contains(err.Error(), "planner") {
		t.Fatalf("expected planner availability error, got plan %+v and error %v", plan, err)
	}
	runs, err := s.ListRuns(t.Context(), "", "", 10)
	if err != nil || len(runs) != 0 {
		t.Fatalf("unavailable planner admitted runs: %v (%v)", runs, err)
	}
}
