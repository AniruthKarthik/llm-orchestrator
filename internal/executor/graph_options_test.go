package executor

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func TestBranchesJoinAndIteration(t *testing.T) {
	s := store.NewMemoryStore()
	e := newLifecycleExecutor(s, nil)
	var itemOrder []string
	if err := e.registry.Register("work", testWorker(func(_ context.Context, _ *ExecutionContext, task *core.Task) (map[string]any, error) {
		switch task.ID {
		case "root":
			return map[string]any{"route": "left", "items": []any{"one", "two"}}, nil
		case "left", "join":
			return map[string]any{"selected": task.ID}, nil
		case "repeat":
			item := task.Input["iteration_item"].(string)
			itemOrder = append(itemOrder, item)
			if len(itemOrder) == 2 {
				return nil, errors.New("retry second item")
			}
			return map[string]any{"item": item}, nil
		default:
			return nil, errors.New("a skipped task ran")
		}
	})); err != nil {
		t.Fatal(err)
	}
	condition := func(value string) *core.ExecutionOptions {
		return &core.ExecutionOptions{When: &core.BranchCondition{
			Source: core.OutputReference{TaskID: "root", Path: []string{"route"}}, Operator: "equals", Value: value,
		}}
	}
	wf := testWorkflow(t, "graph",
		core.NewTask("root", "graph", "work", "", nil, nil),
		core.NewTask("left", "graph", "work", "", nil, []string{"root"}),
		core.NewTask("right", "graph", "work", "", nil, []string{"root"}).WithApproval(true),
		core.NewTask("join", "graph", "work", "", nil, []string{"left", "right"}),
		core.NewTask("skip", "graph", "work", "", nil, []string{"right"}),
		core.NewTask("repeat", "graph", "work", "", nil, []string{"root", "join"}),
	)
	wf.Tasks["left"].Options = condition("left")
	wf.Tasks["right"].Options = condition("right")
	wf.Tasks["join"].Options = &core.ExecutionOptions{Join: "any"}
	wf.Tasks["repeat"].Options = &core.ExecutionOptions{ForEach: &core.Iteration{
		Source: core.OutputReference{TaskID: "root", Path: []string{"items"}}, Limit: 2,
	}}
	wf.Tasks["repeat"].WithRetryPolicy(core.RetryPolicy{MaxRetries: 1, Strategy: core.RetryStrategyImmediate})
	ctx := context.Background()
	if err := e.Execute(ctx, wf); err != nil {
		t.Fatal(err)
	}
	run, err := s.GetRun(ctx, wf.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != store.RunCompleted || len(run.Approvals) != 0 {
		t.Fatalf("unexpected run state: %+v", run.RunRecord)
	}
	if !reflect.DeepEqual(itemOrder, []string{"one", "two", "two"}) {
		t.Fatalf("iteration order: %v", itemOrder)
	}
	for _, task := range run.Tasks {
		switch task.ID {
		case "right", "skip":
			if task.Status != "SKIPPED" || task.SkipReason != core.SkipCondition {
				t.Fatalf("wrong skip state: %+v", task)
			}
		case "repeat":
			want := []any{map[string]any{"item": "one"}, map[string]any{"item": "two"}}
			if !reflect.DeepEqual(task.Output["items"], want) || task.Input["iteration_item"] != nil {
				t.Fatalf("wrong iteration result: %+v", task)
			}
		}
	}
	attempts := 0
	for _, attempt := range run.Attempts {
		if attempt.ID != "repeat" {
			continue
		}
		attempts++
		if attempt.Iteration == nil || *attempt.Iteration != min(1, attempts-1) {
			t.Fatalf("iteration attempt not recorded: %+v", attempt)
		}
		if attempts == 2 && attempt.Status != "FAILED" {
			t.Fatalf("lost failed item attempt: %+v", attempt)
		}
	}
	if attempts != 3 {
		t.Fatalf("got %d attempts for repeat", attempts)
	}
}

func TestIterationLimitBeforeWorkerCall(t *testing.T) {
	for _, size := range []int{0, 3} {
		s := store.NewMemoryStore()
		e := newLifecycleExecutor(s, nil)
		if err := e.registry.Register("work", testWorker(func(_ context.Context, _ *ExecutionContext, task *core.Task) (map[string]any, error) {
			if task.ID == "root" {
				return map[string]any{"items": make([]any, size)}, nil
			}
			t.Error("iteration worker was called with an empty or over-limit input")
			return nil, nil
		})); err != nil {
			t.Fatal(err)
		}
		wf := testWorkflow(t, "bounded", core.NewTask("root", "bounded", "work", "", nil, nil), core.NewTask("iterate", "bounded", "work", "", nil, []string{"root"}))
		wf.Tasks["iterate"].Options = &core.ExecutionOptions{ForEach: &core.Iteration{Source: core.OutputReference{TaskID: "root", Path: []string{"items"}}, Limit: 2}}
		err := e.Execute(context.Background(), wf)
		if (err != nil) != (size == 3) {
			t.Fatalf("size %d: %v", size, err)
		}
	}
}

func TestAnyJoinDoesNotIgnoreFailedDependency(t *testing.T) {
	wf := testWorkflow(t, "join-test", core.NewTask("one", "join-test", "work", "", nil, nil), core.NewTask("two", "join-test", "work", "", nil, nil), core.NewTask("join", "join-test", "work", "", nil, []string{"one", "two"}))
	wf.Tasks["one"].Status = core.TaskCompleted
	wf.Tasks["two"].Status = core.TaskFailed
	wf.Tasks["join"].Options = &core.ExecutionOptions{Join: "any"}
	reason, err := taskGate(wf, wf.Tasks["join"])
	if reason != core.SkipDependency || err == nil {
		t.Fatalf("wrong join decision: %q %v", reason, err)
	}
}
