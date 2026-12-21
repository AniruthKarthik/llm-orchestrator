package executor

import (
	"context"
	"fmt"
	"log"
	"log/slog"
	"runtime/debug"
	"sync"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

// Supervisor monitors running workflows and tasks for stuck execution paths.
type Supervisor struct {
	store    store.Store
	executor *Executor
	interval time.Duration
	cancel   context.CancelFunc
	mu       sync.Mutex
	done     chan struct{}
}

// NewSupervisor creates a new supervisor instance.
func NewSupervisor(s store.Store, e *Executor, interval time.Duration) *Supervisor {
	return &Supervisor{
		store:    s,
		executor: e,
		interval: interval,
	}
}

// Start begins the supervision loop.
func (s *Supervisor) Start() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	s.done = make(chan struct{})
	go func(done chan struct{}) {
		defer close(done)
		s.loop(ctx)
	}(s.done)
}

// Stop halts the supervisor.
func (s *Supervisor) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done != nil {
		s.cancel()
		<-s.done
		s.done = nil
	}
}

func (s *Supervisor) loop(ctx context.Context) {
	ticker := time.NewTicker(max(time.Millisecond, s.interval))
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := s.store.PruneFiles(ctx, time.Now()); err != nil {
				slog.Error("file retention failed")
			}
			if _, err := s.store.PruneVoiceSessions(ctx, time.Now()); err != nil {
				slog.Error("voice session retention failed")
			}
			if err := s.checkStuckTasks(ctx); err != nil {
				log.Printf("Supervisor error checking stuck tasks: %v", err)
			}
		}
	}
}

func (s *Supervisor) checkStuckTasks(ctx context.Context) error {
	workflows, err := s.store.ListOverdueWorkflows(ctx, time.Now().Add(-5*time.Second))
	if err != nil {
		return fmt.Errorf("find workflows with overdue tasks: %w", err)
	}
	for _, workflow := range workflows {
		if alerts := s.executor.Alerts(); alerts != nil {
			alerts.RecordStuckRun(workflow.WorkflowID, workflow.RunID, time.Now().UTC())
		}
		if workflow.RunID == "" {
			s.executor.CancelWorkflow(workflow.WorkflowID)
		} else {
			_ = s.executor.CancelRun(workflow.WorkflowID, workflow.RunID)
		}
	}
	return nil
}

// PanicRecoveryMiddleware catches panics in task handlers and converts them to errors.
func PanicRecoveryMiddleware(next TaskHandler) TaskHandler {
	return func(ctx context.Context, execCtx *ExecutionContext, task *core.Task) (output map[string]any, err error) {
		defer func() {
			if r := recover(); r != nil {
				slog.Error("task handler panicked", "panic", r, "stack", string(debug.Stack()))
				err = fmt.Errorf("task panicked: %v", r)
			}
		}()

		return next(ctx, execCtx, task)
	}
}
