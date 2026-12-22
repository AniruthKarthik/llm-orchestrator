package executor

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/agents"
	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

type testWorker func(context.Context, *ExecutionContext, *core.Task) (map[string]any, error)

func (w testWorker) Execute(ctx context.Context, ec *ExecutionContext, task *core.Task) (map[string]any, error) {
	return w(ctx, ec, task)
}

func newLifecycleExecutor(s store.Store, bus *events.EventBus) *Executor {
	return NewExecutor(NewWorkerRegistry(), agents.NewAgentRegistry(),
		core.NewMemoryRegistry(), core.NewToolRegistry(), core.NewToolPolicy(), bus, s)
}

func testWorkflow(t *testing.T, id string, tasks ...*core.Task) *core.Workflow {
	t.Helper()
	wf := core.NewWorkflow(id, id, "")
	for _, task := range tasks {
		if err := wf.AddTask(task); err != nil {
			t.Fatal(err)
		}
	}
	return wf
}

func TestContinueOnFailureSkipsDescendants(t *testing.T) {
	for _, policy := range []core.FailurePolicy{core.FailurePolicyContinueOnFailure, core.FailurePolicyFailFast} {
		t.Run(string(policy), func(t *testing.T) {
			s := store.NewMemoryStore()
			e := newLifecycleExecutor(s, nil)
			failure := errors.New("fake provider failed")
			if err := e.registry.Register("work", testWorker(func(_ context.Context, _ *ExecutionContext, task *core.Task) (map[string]any, error) {
				if task.ID == "bad" {
					return nil, failure
				}
				return map[string]any{"response": task.ID}, nil
			})); err != nil {
				t.Fatal(err)
			}
			wf := testWorkflow(t, "diamond",
				core.NewTask("start", "diamond", "work", "", nil, nil),
				core.NewTask("good", "diamond", "work", "", nil, []string{"start"}),
				core.NewTask("bad", "diamond", "work", "", nil, []string{"start"}),
				core.NewTask("join", "diamond", "work", "", nil, []string{"good", "bad"}),
				core.NewTask("independent", "diamond", "work", "", nil, []string{"good"}))
			wf.WithFailurePolicy(policy)
			if err := e.Execute(context.Background(), wf); !errors.Is(err, failure) {
				t.Fatalf("execute: %v", err)
			}
			stored, err := s.GetWorkflow(t.Context(), wf.ID)
			if err != nil || stored.Status != string(core.WorkflowFailed) || stored.FailurePolicy != policy {
				t.Fatalf("workflow %+v, %v", stored, err)
			}
			wantJoin := core.TaskSkipped
			wantIndependent := core.TaskCompleted
			if policy == core.FailurePolicyFailFast {
				wantJoin, wantIndependent = core.TaskCanceled, core.TaskCanceled
			}
			for id, want := range map[string]core.TaskStatus{"join": wantJoin, "independent": wantIndependent, "bad": core.TaskFailed} {
				record, err := s.GetTask(t.Context(), wf.ID, id)
				if err != nil || record.Status != string(want) || record.FinishedAt == nil {
					t.Errorf("task %s: got %+v, %v, want %s", id, record, err, want)
				}
			}
		})
	}
}

func TestApprovalRejectionAndStaleDecision(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	s := store.NewMemoryStore()
	bus := events.NewEventBus(1)
	e := newLifecycleExecutor(s, bus).WithConcurrencyLimit(1)
	waiting := make(chan string, 2)
	bus.Subscribe(events.TaskWaitingForApproval, func(event events.Event) {
		waiting <- event.Payload["approvalId"].(string)
	})
	var calls atomic.Int32
	if err := e.registry.Register("work", testWorker(func(_ context.Context, _ *ExecutionContext, _ *core.Task) (map[string]any, error) {
		calls.Add(1)
		return map[string]any{"ok": true}, nil
	})); err != nil {
		t.Fatal(err)
	}
	start := func() <-chan error {
		done := make(chan error, 1)
		wf := testWorkflow(t, "approval", core.NewTask("task", "approval", "work", "", nil, nil).WithApproval(true))
		go func() { done <- e.Execute(ctx, wf) }()
		return done
	}
	readApproval := func() string {
		t.Helper()
		select {
		case id := <-waiting:
			return id
		case <-ctx.Done():
			t.Fatal("approval did not arrive")
			return ""
		}
	}
	done := start()
	first := readApproval()
	if err := e.Execute(ctx, testWorkflow(t, "independent", core.NewTask("task", "independent", "work", "", nil, nil))); err != nil {
		t.Fatalf("approval held limiter: %v", err)
	}
	if err := e.DecideApproval(t.Context(), "approval", "task", first, false); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, ErrApprovalRejected) {
		t.Fatalf("expected rejection, got %v", err)
	}
	done = start()
	second := readApproval()
	if err := e.DecideApproval(t.Context(), "approval", "task", first, true); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("stale approval accepted: %v", err)
	}
	if err := e.DecideApproval(t.Context(), "approval", "task", second, true); err != nil {
		t.Fatal(err)
	}
	if err := e.DecideApproval(t.Context(), "approval", "task", second, true); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("duplicate approval accepted: %v", err)
	}
	if err := <-done; err != nil || calls.Load() != 2 {
		t.Fatalf("second run: %v, calls %d", err, calls.Load())
	}
	artifacts, err := s.ListAllArtifacts(t.Context())
	if err != nil || len(artifacts) != 2 || artifacts[0].ID == artifacts[1].ID {
		t.Fatalf("artifacts with repeated local task IDs: %+v, %v", artifacts, err)
	}
}

func TestResumeRetainsCommittedTasksAndUsesLatestOutput(t *testing.T) {
	s := store.NewMemoryStore()
	e := newLifecycleExecutor(s, nil)
	var rootCount, downstreamCount int
	if err := e.registry.Register("work", testWorker(func(_ context.Context, _ *ExecutionContext, task *core.Task) (map[string]any, error) {
		if task.ID == "start" {
			rootCount++
			return map[string]any{"attempt": rootCount}, nil
		}
		downstreamCount++
		if downstreamCount == 1 {
			return nil, errors.New("interrupted downstream task")
		}
		deps := task.Input["dep_outputs"].(map[string]any)
		return deps["start"].(map[string]any), nil
	})); err != nil {
		t.Fatal(err)
	}
	wf := testWorkflow(t, "resume", core.NewTask("start", "resume", "work", "", nil, nil),
		core.NewTask("end", "resume", "work", "", nil, []string{"start"}))
	if err := e.Execute(context.Background(), wf); err == nil {
		t.Fatal("expected first run to fail")
	}
	if err := e.Resume(context.Background(), wf.ID); err != nil {
		t.Fatal(err)
	}
	task, err := s.GetTask(t.Context(), wf.ID, "end")
	if err != nil || rootCount != 1 || task.Output["attempt"] != 1 || task.Input["dep_outputs"] != nil {
		t.Fatalf("unexpected resumed task: %+v, root calls %d, %v", task, rootCount, err)
	}
	wf.ResetForRun(false)
	if err := e.Execute(context.Background(), wf); err != nil {
		t.Fatal(err)
	}
	artifacts, err := s.ListArtifactsByWorkflow(t.Context(), wf.ID)
	if err != nil || len(artifacts) != 2 {
		t.Fatalf("rerun did not replace outputs: %+v, %v", artifacts, err)
	}
	for _, artifact := range artifacts {
		if artifact.Data.(map[string]any)["attempt"] != 2 {
			t.Fatalf("stale artifact after rerun: %+v", artifact)
		}
	}
}

type completionFailureStore struct{ *store.MemoryStore }

func (s completionFailureStore) CompleteTask(context.Context, store.TaskRecord, store.ArtifactRecord) error {
	return errors.New("artifact unavailable")
}

func TestCompletionFailureProducesFailedTask(t *testing.T) {
	s := completionFailureStore{store.NewMemoryStore()}
	e := newLifecycleExecutor(s, nil)
	if err := e.registry.Register("work", testWorker(func(_ context.Context, _ *ExecutionContext, _ *core.Task) (map[string]any, error) {
		return map[string]any{"result": "draft"}, nil
	})); err != nil {
		t.Fatal(err)
	}
	wf := testWorkflow(t, "atomic", core.NewTask("task", "atomic", "work", "", nil, nil))
	if err := e.Execute(context.Background(), wf); err == nil {
		t.Fatal("expected atomic completion to fail")
	}
	task, err := s.GetTask(t.Context(), wf.ID, "task")
	if err != nil || task.Status != string(core.TaskFailed) || len(task.Output) != 0 {
		t.Fatalf("partial task completion: %+v, %v", task, err)
	}
}
