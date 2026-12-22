package executor

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/agents"
	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func TestConcurrencyStress(t *testing.T) {
	// Setup dependencies
	s := store.NewMemoryStore()
	eb := events.NewEventBus(100)
	wr := NewWorkerRegistry()
	ar := agents.NewAgentRegistry()

	mem := core.NewMemoryRegistry()
	tr := core.NewToolRegistry()
	tp := core.NewToolPolicy()

	// Register a simple worker
	if err := wr.Register("test-task", &dummyWorker{}); err != nil {
		t.Fatal(err)
	}

	exec := NewExecutor(wr, ar, mem, tr, tp, eb, s)
	exec.WithConcurrencyLimit(50)

	var wg sync.WaitGroup
	numWorkflows := 20
	errChan := make(chan error, numWorkflows)

	for i := 0; i < numWorkflows; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()

			wfID := fmt.Sprintf("wf-%d", id)
			workflow := core.NewWorkflow(wfID, "Stress Workflow", "Testing concurrency")

			// Add 5 tasks to each workflow
			for j := 0; j < 5; j++ {
				taskID := fmt.Sprintf("t-%d-%d", id, j)
				var deps []string
				if j > 0 {
					deps = []string{fmt.Sprintf("t-%d-%d", id, j-1)}
				}
				task := core.NewTask(taskID, wfID, "test-task", "desc", nil, deps)
				if err := workflow.AddTask(task); err != nil {
					t.Error(err)
					return
				}
			}

			if err := exec.Execute(context.Background(), workflow); err != nil {
				errChan <- fmt.Errorf("workflow %d failed: %w", id, err)
			}
		}(i)
	}

	wg.Wait()
	close(errChan)

	for err := range errChan {
		if err != nil {
			t.Error(err)
		}
	}
}

type dummyWorker struct{}

func (w *dummyWorker) Execute(ctx context.Context, execCtx *ExecutionContext, task *core.Task) (map[string]any, error) {
	// Simulate some work
	time.Sleep(10 * time.Millisecond)
	return map[string]any{"status": "ok"}, nil
}

func TestWideStageCompletesWithBoundedWorkers(t *testing.T) {
	db := store.NewMemoryStore()
	bus := events.NewEventBus(1)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	defer func() {
		if err := bus.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	}()
	workers := NewWorkerRegistry()
	if err := workers.Register("constant", constantWorkflowWorker{}); err != nil {
		t.Fatal(err)
	}
	exec := NewExecutor(workers, agents.NewAgentRegistry(), core.NewMemoryRegistry(),
		core.NewToolRegistry(), core.NewToolPolicy(), bus, db).WithConcurrencyLimit(4)
	wf := core.NewWorkflow("wide", "Wide", "")
	for i := range maxStageWorkers*2 + 3 {
		id := fmt.Sprintf("task-%03d", i)
		if err := wf.AddTask(core.NewTask(id, wf.ID, "constant", "", nil, nil)); err != nil {
			t.Fatal(err)
		}
	}
	if err := exec.Execute(ctx, wf); err != nil {
		t.Fatal(err)
	}
	run, err := db.GetRun(ctx, wf.RunID)
	if err != nil || run.Status != store.RunCompleted || len(run.Artifacts) != maxStageWorkers*2+3 {
		t.Fatalf("wide run status %q, artifact count %d, error %v", run.Status, len(run.Artifacts), err)
	}
}

type constantWorkflowWorker struct{}

func (constantWorkflowWorker) Execute(context.Context, *ExecutionContext, *core.Task) (map[string]any, error) {
	return map[string]any{"output": "ok"}, nil
}
