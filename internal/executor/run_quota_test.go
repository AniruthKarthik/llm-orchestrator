package executor

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func TestRunQuotaRejectionIsTerminal(t *testing.T) {
	ctx := t.Context()
	db := store.NewMemoryStore()
	if _, err := db.SetBudget(ctx, store.BudgetPolicy{MaxConcurrentRuns: 1}); err != nil {
		t.Fatal(err)
	}
	agent := core.AgentSpec{ID: "specialist", Name: "Specialist", Role: "EXECUTOR", Provider: "unused", Model: "fixture", Capabilities: []string{"research"}}
	if _, err := db.SaveAgentVersion(ctx, agent, "owner"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.PublishAgentVersion(ctx, agent.ID, 1); err != nil {
		t.Fatal(err)
	}
	e := newLifecycleExecutor(db, nil)
	plan, err := e.StartGoal(ctx, GoalRequest{Goal: "Research a topic", RequiredCapabilities: []string{"research"}})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.After(3 * time.Second)
	poll := time.NewTicker(10 * time.Millisecond)
	defer poll.Stop()
	for {
		parent, err := db.GetRun(ctx, plan.RunID)
		if err != nil {
			t.Fatal(err)
		}
		if parent.Status == store.RunFailed {
			break
		}
		select {
		case <-deadline:
			t.Fatalf("goal did not fail after quota denial: %s", parent.Status)
		case <-poll.C:
		}
	}
	handoffs, err := db.ListHandoffs(ctx, plan.RunID)
	if err != nil || len(handoffs) != 1 || handoffs[0].Status != store.HandoffFailed {
		t.Fatalf("expected one failed handoff, got %v (%v)", handoffs, err)
	}
	child, err := db.GetRun(ctx, handoffs[0].ChildRunID)
	if err != nil || child.Status != store.RunFailed || child.StartedAt != nil || !strings.Contains(child.Error, "concurrent run limit") {
		t.Fatalf("denied goal child must fail without starting, got %+v (%v)", child.RunRecord, err)
	}
	if len(child.Tasks) != 1 || child.Tasks[0].Status != string(core.TaskCanceled) {
		t.Fatalf("denied child tasks are not terminal: %+v", child.Tasks)
	}

	now := time.Now()
	active := store.WorkflowRecord{ID: "active", Name: "active", RunID: "active-run", Status: store.RunRunning, CreatedAt: now, StartedAt: &now}
	if err := db.CreateRun(ctx, store.RunRecord{ID: active.RunID, WorkflowID: active.ID, Status: store.RunQueued, CreatedAt: now, Definition: store.Definition{Workflow: active}}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := db.StartRun(ctx, active, nil); err != nil {
		t.Fatal(err)
	}
	wf := testWorkflow(t, "denied", core.NewTask("work", "denied", "unused", "", nil, nil))
	if err := e.Execute(ctx, wf); !errors.Is(err, store.ErrBudgetExhausted) || err.Error() != child.Error {
		t.Fatalf("workflow did not report a clean quota rejection: %v", err)
	}
	denied, err := db.GetRun(ctx, wf.RunID)
	if err != nil || denied.Status != store.RunFailed || denied.StartedAt != nil || len(denied.Tasks) != 1 || denied.Tasks[0].Status != string(core.TaskCanceled) {
		t.Fatalf("denied workflow did not terminate cleanly: %+v (%v)", denied, err)
	}
	entries, err := db.ListRunEvents(ctx, wf.RunID, 20)
	if err != nil {
		t.Fatal(err)
	}
	var alerted bool
	for _, entry := range entries {
		if entry.Type == string(events.WorkflowStarted) {
			t.Fatal("denied run recorded a start event")
		}
		alerted = alerted || entry.Type == string(events.BudgetExhausted)
	}
	if !alerted {
		t.Fatal("denied run did not record a quota alert")
	}
}
