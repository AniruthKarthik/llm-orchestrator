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
	ready     chan struct{}
	execution bool
}

// SetOverlapPolicies configures reject (default) or FIFO queue per workflow.
func (e *Executor) SetOverlapPolicies(policies map[string]string) error {
	for id, policy := range policies {
		if id == "" || (policy != "reject" && policy != "queue") {
			return errors.New("invalid workflow overlap policy")
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.overlapPolicies = make(map[string]string, len(policies))
	for id, policy := range policies {
		e.overlapPolicies[id] = policy
	}
	return nil
}
func (e *Executor) Reserve(ctx context.Context, id string) (*Reservation, error) {
	return e.reserve(ctx, id, false, false)
}
func (e *Executor) ReserveExecution(ctx context.Context, id string) (*Reservation, error) {
	return e.reserve(ctx, id, true, false)
}
func (e *Executor) ownedLocked(r *Reservation) bool {
	if e.reservations[r.id] == r {
		return true
	}
	for _, pending := range e.waiting[r.id] {
		if pending == r {
			return true
		}
	}
	return false
}
func (e *Executor) reservationCountLocked() int {
	count := len(e.reservations)
	for _, pending := range e.waiting {
		count += len(pending)
	}
	return count
}
func (e *Executor) reserve(ctx context.Context, id string, execution, recovery bool) (*Reservation, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.stopping {
		return nil, ErrShuttingDown
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	active := e.reservations[id] != nil
	if active && !recovery && (!execution || !e.reservations[id].execution || e.overlapPolicies[id] != "queue") {
		return nil, fmt.Errorf("%w: workflow %s", store.ErrConflict, id)
	}
	if e.reservationCountLocked() >= maxWorkflowReservations || (!recovery && active && len(e.waiting[id]) >= 8) {
		return nil, ErrAtCapacity
	}
	if e.reservationCountLocked() == 0 {
		e.drained = make(chan struct{})
	}
	ctx, cancel := context.WithCancel(ctx)
	r := &Reservation{executor: e, id: id, ctx: ctx, cancel: cancel, ready: make(chan struct{}), execution: execution}
	if active {
		if e.waiting == nil {
			e.waiting = make(map[string][]*Reservation)
		}
		e.waiting[id] = append(e.waiting[id], r)
	} else {
		e.reservations[id] = r
		close(r.ready)
	}
	return r, nil
}
func (r *Reservation) Release() {
	e := r.executor
	r.cancel()
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.ownedLocked(r) {
		return
	}
	if e.reservations[r.id] == r {
		delete(e.workflowCancels, r.id)
		if pending := e.waiting[r.id]; len(pending) > 0 {
			next := pending[0]
			e.reservations[r.id] = next
			e.waiting[r.id] = pending[1:]
			close(next.ready)
		} else {
			delete(e.reservations, r.id)
			delete(e.waiting, r.id)
		}
	} else {
		for i, pending := range e.waiting[r.id] {
			if pending == r {
				e.waiting[r.id] = append(e.waiting[r.id][:i], e.waiting[r.id][i+1:]...)
				break
			}
		}
	}
	if e.reservationCountLocked() == 0 {
		close(e.drained)
	}
}
func (r *Reservation) Execute(workflow *core.Workflow) error {
	e := r.executor
	select {
	case <-r.ready:
	default:
		select {
		case <-r.ctx.Done():
			e.mu.RLock()
			runID := r.run.ID
			e.mu.RUnlock()
			if runID != "" {
				now := time.Now()
				record := store.WorkflowToRecord(workflow)
				record.Status, record.FinishedAt = string(core.WorkflowFailed), &now
				ctx, cancel := persistenceContext(r.ctx)
				defer cancel()
				if err := e.store.FinishRun(ctx, record, store.RunCanceled, r.ctx.Err().Error()); err != nil {
					return err
				}
				e.broadcastEvent(store.RunTransition(record, store.RunCanceled, r.ctx.Err().Error()))
			}
			return r.ctx.Err()
		case <-r.ready:
		}
	}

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
	for _, pending := range e.waiting {
		for _, reservation := range pending {
			reservation.cancel()
		}
	}
	for _, cancelGoal := range e.goalCancels {
		cancelGoal(errGoalCanceled)
	}
}

func (e *Executor) Wait(ctx context.Context) error {
	e.mu.RLock()
	done := e.drained
	goalsDone := e.goalsDone
	e.mu.RUnlock()
	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if goalsDone != nil {
		select {
		case <-goalsDone:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}
