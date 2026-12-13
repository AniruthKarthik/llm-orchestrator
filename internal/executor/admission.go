package executor

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

var (
	ErrShuttingDown = errors.New("executor is shutting down")
	ErrAtCapacity   = errors.New("executor has reached its workflow admission limit")
)

const maxWorkflowReservations = 64

// Reservation excludes definition writes and other executions for one workflow.
type Reservation struct {
	executor  *Executor
	id        string
	ctx       context.Context
	cancel    context.CancelFunc
	used      bool
	preparing bool
	run       store.RunRecord
	artifacts []store.ArtifactRecord
}

func (e *Executor) Reserve(ctx context.Context, id string) (*Reservation, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.stopping {
		return nil, ErrShuttingDown
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, exists := e.reservations[id]; exists {
		return nil, fmt.Errorf("%w: workflow %s", store.ErrConflict, id)
	}
	if len(e.reservations) >= maxWorkflowReservations {
		return nil, ErrAtCapacity
	}
	if len(e.reservations) == 0 {
		e.drained = make(chan struct{})
	}
	ctx, cancel := context.WithCancel(ctx)
	reservation := &Reservation{executor: e, id: id, ctx: ctx, cancel: cancel}
	e.reservations[id] = reservation
	return reservation, nil
}

func (r *Reservation) Release() {
	e := r.executor
	r.cancel()
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.reservations[r.id] == r {
		delete(e.reservations, r.id)
		delete(e.workflowCancels, r.id)
		if len(e.reservations) == 0 {
			close(e.drained)
		}
	}
}

func (r *Reservation) Execute(workflow *core.Workflow) error {
	e := r.executor
	e.mu.RLock()
	run, artifacts := r.run, r.artifacts
	e.mu.RUnlock()
	if run.ID == "" {
		var err error
		run, err = r.PrepareRun(r.ctx, "", workflow)
		if err != nil {
			return err
		}
	}
	e.mu.Lock()
	if r.used || e.reservations[r.id] != r || workflow.ID != r.id || workflow.RunID != run.ID {
		e.mu.Unlock()
		return errors.New("invalid execution reservation")
	}
	r.used = true
	e.workflowCancels[r.id] = r.cancel
	middleware := append([]WorkflowMiddleware(nil), e.workflowMiddlewares...)
	e.mu.Unlock()

	handler := ApplyWorkflowMiddleware(func(ctx context.Context, workflow *core.Workflow) error {
		return e.execute(ctx, workflow, run, artifacts)
	}, middleware...)
	err := handler(r.ctx, workflow)
	// Finish a queued admission even when middleware or preparation prevents the executor from starting it.
	if err != nil {
		now := time.Now()
		record := store.WorkflowToRecord(workflow)
		record.Status, record.FinishedAt = string(core.WorkflowFailed), &now
		status := store.RunFailed
		if r.ctx.Err() != nil {
			status = store.RunCanceled
		}
		persist, cancel := persistenceContext(r.ctx)
		defer cancel()
		if terminalErr := e.store.FinishRun(persist, record, status, err.Error()); terminalErr == nil {
			e.broadcastEvent(store.RunTransition(record, status, err.Error()))
		} else if !errors.Is(terminalErr, store.ErrConflict) {
			return errors.Join(err, terminalErr)
		}
	}
	return err
}

func (e *Executor) StopAdmission() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.stopping = true
	for _, reservation := range e.reservations {
		reservation.cancel()
	}
}

func (e *Executor) Wait(ctx context.Context) error {
	e.mu.RLock()
	done := e.drained
	e.mu.RUnlock()
	if done == nil {
		return nil
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
