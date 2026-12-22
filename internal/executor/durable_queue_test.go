package executor

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

type deniedEventStore struct{ store.Store }

func (deniedEventStore) SaveEvent(context.Context, store.EventRecord) error { return store.ErrConflict }

func TestRejectedDurableEventIsNotBroadcast(t *testing.T) {
	bus := events.NewEventBus(1)
	delivered := make(chan events.Event, 1)
	bus.Subscribe(events.StageStarted, func(event events.Event) { delivered <- event })
	e := newLifecycleExecutor(deniedEventStore{store.NewMemoryStore()}, bus)
	e.publishEvent(t.Context(), events.Event{Type: events.StageStarted, RunID: "stale-run"})
	if err := bus.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-delivered:
		t.Fatal("rejected event reached live clients")
	default:
	}
}

func TestRecoverAcceptedQueue(t *testing.T) {
	db := store.NewMemoryStore()
	before := newLifecycleExecutor(db, nil)
	wf := testWorkflow(t, "restart", core.NewTask("step", "restart", "work", "", nil, nil))
	r, err := before.Reserve(t.Context(), wf.ID)
	if err != nil {
		t.Fatal(err)
	}
	run, err := r.PrepareRun(t.Context(), "accepted", wf)
	if err != nil {
		t.Fatal(err)
	}
	r.Release()
	if count, err := db.InterruptRuns(t.Context()); err != nil || count != 0 {
		t.Fatalf("interrupted unclaimed work: %d %v", count, err)
	}
	after := newLifecycleExecutor(db, nil)
	var calls atomic.Int32
	if err := after.registry.Register("work", testWorker(func(context.Context, *ExecutionContext, *core.Task) (map[string]any, error) {
		calls.Add(1)
		return map[string]any{"ok": true}, nil
	})); err != nil {
		t.Fatal(err)
	}
	if err := after.RecoverQueued(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := after.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, err := db.GetRun(t.Context(), run.ID)
	if err != nil || got.Status != store.RunCompleted || calls.Load() != 1 {
		t.Fatal(got.Status, calls.Load(), err)
	}
	if err := after.RecoverQueued(t.Context()); err != nil || calls.Load() != 1 {
		t.Fatal("duplicate recovery", err)
	}
}

func TestQueuedOverlapAndCancellation(t *testing.T) {
	db := store.NewMemoryStore()
	e := newLifecycleExecutor(db, nil)
	if err := e.SetOverlapPolicies(map[string]string{"serial": "queue"}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	started := make(chan string, 3)
	release := make(chan struct{})
	if err := e.registry.Register("work", testWorker(func(ctx context.Context, _ *ExecutionContext, task *core.Task) (map[string]any, error) {
		started <- task.RunID
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return map[string]any{"ok": true}, nil
	})); err != nil {
		t.Fatal(err)
	}
	submit := func(id string) *Reservation {
		t.Helper()
		wf := testWorkflow(t, "serial", core.NewTask("step", "serial", "work", "", nil, nil))
		r, err := e.ReserveExecution(ctx, wf.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.PrepareRun(ctx, id, wf); err != nil {
			t.Fatal(err)
		}
		go func() { defer r.Release(); _ = r.Execute(wf) }()
		return r
	}
	submit("first")
	select {
	case id := <-started:
		if id != "first" {
			t.Fatal(id)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	submit("second")
	if err := e.CancelRun("serial", "second"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Reserve(ctx, "serial"); err == nil {
		t.Fatal("definition mutation was allowed while queued")
	}
	submit("third")
	select {
	case id := <-started:
		t.Fatal("overlapping execution", id)
	default:
	}
	close(release)
	if err := e.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	second, err := db.GetRun(ctx, "second")
	if err != nil || second.Status != store.RunCanceled {
		t.Fatal(second.Status, err)
	}
	third, err := db.GetRun(ctx, "third")
	if err != nil || third.Status != store.RunCompleted {
		t.Fatal(third.Status, err)
	}
}

func TestQueuedGoalWorkIsNeverRecoveredAsAnOrdinaryWorkflow(t *testing.T) {
	t.Run("memory", func(t *testing.T) { checkQueuedGoalRecovery(t, store.NewMemoryStore()) })
	t.Run("postgres", func(t *testing.T) { checkQueuedGoalRecovery(t, newExecutorPostgresTestStore(t)) })
}

func checkQueuedGoalRecovery(t *testing.T, db store.Store) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	exec := newLifecycleExecutor(db, nil)
	var calls atomic.Int32
	if err := exec.registry.Register("work", testWorker(func(context.Context, *ExecutionContext, *core.Task) (map[string]any, error) {
		calls.Add(1)
		return nil, nil
	})); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	workflow := store.WorkflowRecord{ID: "goal-parent", RunID: "parent", Name: "Goal Coordinator", CreatedAt: now}
	for _, runID := range []string{"parent", "child", "legacy-continuation"} {
		project := workflow
		project.RunID = runID
		parent := ""
		switch runID {
		case "child":
			parent = "parent"
		case "legacy-continuation":
			parent = "child"
		}
		task := store.TaskRecord{ID: "step", Name: "work", WorkflowID: project.ID, RunID: runID, Status: string(core.TaskPending)}
		if err := db.CreateRun(ctx, store.RunRecord{
			ID: runID, ParentID: parent, WorkflowID: project.ID, Status: store.RunQueued, CreatedAt: now,
			Definition: store.Definition{Workflow: project, Tasks: []store.TaskRecord{task}},
		}, []store.TaskRecord{task}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.RecordHandoff(ctx, store.HandoffRecord{
		ID: "handoff", ParentRunID: "parent", ChildRunID: "child", Capability: "summary",
	}); err != nil {
		t.Fatal(err)
	}
	if err := exec.RecoverQueued(ctx); err != nil {
		t.Fatal(err)
	}
	if err := exec.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"parent", "child", "legacy-continuation"} {
		detail, err := db.GetRun(ctx, id)
		if err != nil || detail.Status != store.RunInterrupted {
			t.Errorf("recovered goal %s = %s, err = %v", id, detail.Status, err)
		}
		history, err := db.ListRunEvents(ctx, id, 10)
		if err != nil || len(history) != 1 || history[0].Type != "WORKFLOW_INTERRUPTED" {
			t.Errorf("recovery should record an interruption for %s: %+v, err = %v", id, history, err)
		}
	}
	handoffs, err := db.ListHandoffs(ctx, "parent")
	if err != nil || len(handoffs) != 1 || handoffs[0].Status != store.HandoffCanceled {
		t.Errorf("interrupted child handoff should be canceled: %+v, err = %v", handoffs, err)
	}
	last, err := db.GetRun(ctx, "legacy-continuation")
	if err != nil {
		t.Fatal(err)
	}
	reservation, err := exec.Reserve(ctx, last.WorkflowID)
	if err != nil {
		t.Fatal(err)
	}
	defer reservation.Release()
	if _, _, err := reservation.PrepareResume(ctx, "resumed", last); !errors.Is(err, store.ErrConflict) {
		t.Errorf("legacy goal continuation should refuse ordinary resume: %v", err)
	}
	if calls.Load() != 0 {
		t.Errorf("recovery dispatched %d goal workers", calls.Load())
	}
}

func TestQueuedAppRunRequiresOwnership(t *testing.T) {
	t.Run("memory", func(t *testing.T) { checkQueuedAppOwnership(t, store.NewMemoryStore()) })
	t.Run("postgres", func(t *testing.T) { checkQueuedAppOwnership(t, newExecutorPostgresTestStore(t)) })
}

func checkQueuedAppOwnership(t *testing.T, db store.Store) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	e := newLifecycleExecutor(db, nil)
	var calls atomic.Int32
	if err := e.registry.Register("work", testWorker(func(context.Context, *ExecutionContext, *core.Task) (map[string]any, error) {
		calls.Add(1)
		return map[string]any{"ok": true}, nil
	})); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"app-unowned", "app-owned", "app-failed"} {
		wf := testWorkflow(t, "wf-"+id, core.NewTask("step", "wf-"+id, "work", "", nil, nil))
		r, err := e.ReserveExecution(ctx, wf.ID)
		if err != nil {
			t.Fatal(err)
		}
		_, err = r.PrepareRun(WithActor(ctx, "app:reports"), id, wf)
		r.Release()
		if err != nil {
			t.Fatal(err)
		}
	}
	failed, err := db.GetRun(ctx, "app-failed")
	if err != nil {
		t.Fatal(err)
	}
	workflow := failed.Definition.Workflow
	now := time.Now().UTC()
	workflow.RunID, workflow.FinishedAt, workflow.Status = failed.ID, &now, string(core.WorkflowFailed)
	if err := db.FinishRun(ctx, workflow, store.RunFailed, "ownership write failed"); err != nil {
		t.Fatal(err)
	}
	continuation := store.RunRecord{
		ID: "old-continuation", WorkflowID: failed.WorkflowID, ParentID: failed.ID, Status: store.RunQueued,
		CreatedAt: now, Projected: true, Definition: failed.Definition,
	}
	continuation.Definition.RequestedBy = "owner"
	resumedTask := failed.Tasks[0]
	resumedTask.RunID = continuation.ID
	if err := db.CreateRun(ctx, continuation, []store.TaskRecord{resumedTask}, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.PublishAppRelease(ctx,
		store.PublishedApp{Slug: "reports", Title: "Reports", Mode: "report", TokenDigest: "fixture-digest"},
		store.AppRelease{TemplateID: "template", TemplateVersion: 1, WorkflowID: "wf-app-owned", ConnectionBindings: map[string]store.AppConnectionBinding{}}); err != nil {
		t.Fatal(err)
	}
	if err := db.RecordAppRun(ctx, store.AppRun{RunID: "app-owned", Slug: "reports", ReleaseVersion: 1}); err != nil {
		t.Fatal(err)
	}
	if err := e.RecoverQueued(ctx); err != nil {
		t.Fatal(err)
	}
	if err := e.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := db.GetRun(ctx, "app-unowned")
	if err != nil || got.Status != store.RunInterrupted || len(got.Tasks) != 1 || got.Tasks[0].Status != string(core.TaskCanceled) {
		t.Fatalf("unowned run status = %s, tasks = %+v, err = %v", got.Status, got.Tasks, err)
	}
	if resumed, err := db.GetRunSummary(ctx, continuation.ID); err != nil || resumed.Status != store.RunInterrupted {
		t.Fatalf("unowned historical continuation status = %s, err = %v", resumed.Status, err)
	}
	owned, err := db.GetRunSummary(ctx, "app-owned")
	if err != nil || owned.Status != store.RunCompleted || calls.Load() != 1 {
		t.Fatalf("owned run = %s, worker calls = %d, err = %v", owned.Status, calls.Load(), err)
	}
}
