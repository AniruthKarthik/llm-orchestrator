package executor

import (
	"context"
	"errors"
	"sort"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

var ErrApprovalRejected = errors.New("approval rejected")

type Approval = store.ApprovalRecord

type pendingApproval struct {
	Approval
	ctx      context.Context
	decision chan bool
}

func (e *Executor) PendingApprovals() []Approval {
	e.mu.RLock()
	defer e.mu.RUnlock()
	pending := make([]Approval, 0, len(e.approvals))
	for _, approval := range e.approvals {
		if approval.ctx.Err() == nil {
			pending = append(pending, approval.Approval)
		}
	}
	sort.Slice(pending, func(i, j int) bool { return pending[i].ID < pending[j].ID })
	return pending
}

func (e *Executor) DecideApproval(ctx context.Context, workflowID, taskID, approvalID string, approved bool) error {
	e.mu.RLock()
	pending := e.approvals[approvalID]
	e.mu.RUnlock()
	if pending == nil || pending.WorkflowID != workflowID || pending.TaskID != taskID || pending.ctx.Err() != nil {
		return store.ErrConflict
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(pending.ctx, cancel)
	defer stop()

	record := pending.Approval
	now := time.Now()
	record.Status, record.DecidedAt = store.ApprovalRejected, &now
	if approved {
		record.Status = store.ApprovalApproved
	}
	if record.RunID != "" {
		if err := e.store.DecideRunApproval(ctx, record); err != nil {
			return err
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.approvals[approvalID] != pending || pending.ctx.Err() != nil {
		return store.ErrConflict
	}
	delete(e.approvals, approvalID)
	pending.decision <- approved
	return nil
}

func (e *Executor) waitForApproval(ctx context.Context, wfID string, task *core.Task) error {
	if err := task.WaitForApproval(); err != nil {
		return err
	}
	pending := &pendingApproval{
		Approval: Approval{ID: core.NewID(), RunID: task.RunID, WorkflowID: wfID, TaskID: task.ID,
			TaskName: task.Name, Status: store.ApprovalPending, CreatedAt: time.Now()},
		ctx: ctx, decision: make(chan bool, 1),
	}
	record := store.TaskToRecord(wfID, task)
	if task.RunID != "" {
		if err := e.store.SaveApproval(ctx, pending.Approval, record); err != nil {
			return err
		}
	} else if err := e.store.UpdateTask(ctx, record); err != nil {
		return err
	}
	e.mu.Lock()
	e.approvals[pending.ID] = pending
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		delete(e.approvals, pending.ID)
		e.mu.Unlock()
		if pending.RunID != "" {
			expired := pending.Approval
			now := time.Now()
			expired.Status, expired.DecidedAt = store.ApprovalExpired, &now
			persist, cancel := persistenceContext(ctx)
			defer cancel()
			if err := e.store.DecideRunApproval(persist, expired); err != nil && !errors.Is(err, store.ErrConflict) {
				e.publish(ctx, events.TaskWaitingForApproval, wfID, task.ID, map[string]any{"approvalId": pending.ID, "expirationError": err.Error()})
			}
		}
	}()

	e.broadcastEvent(store.ApprovalTransition(pending.Approval))
	select {
	case <-ctx.Done():
		return ctx.Err()
	case approved := <-pending.decision:
		if err := ctx.Err(); err != nil {
			return err
		}
		if !approved {
			return ErrApprovalRejected
		}
		if err := task.Approve(); err != nil {
			return err
		}
		return e.store.UpdateTask(ctx, store.TaskToRecord(wfID, task))
	}
}
