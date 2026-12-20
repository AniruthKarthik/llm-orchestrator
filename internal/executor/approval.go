package executor

import (
	"context"
	"errors"
	"fmt"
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
	return e.DecideApprovalWithOptions(ctx, workflowID, taskID, approvalID, approved, "", "")
}

func (e *Executor) DecideApprovalWithOptions(ctx context.Context, workflowID, taskID, approvalID string, approved bool, expectedDigest, reason string) error {
	cleanReason, err := validateReason(reason)
	if err != nil {
		return err
	}
	e.mu.RLock()
	pending := e.approvals[approvalID]
	e.mu.RUnlock()
	if pending == nil || pending.WorkflowID != workflowID || pending.TaskID != taskID || pending.ctx.Err() != nil {
		return store.ErrConflict
	}
	if expectedDigest != "" && pending.ParamDigest != "" && expectedDigest != pending.ParamDigest {
		return fmt.Errorf("%w: approval parameters no longer match preview", store.ErrConflict)
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(pending.ctx, cancel)
	defer stop()

	now := time.Now().UTC()
	if approved && pending.ExpiresAt != nil && !now.Before(*pending.ExpiresAt) {
		e.invalidateOrExpireApproval(ctx, pending.Approval, store.ApprovalExpired, "approval expired")
		e.mu.Lock()
		if e.approvals[approvalID] == pending {
			delete(e.approvals, approvalID)
			pending.decision <- false
		}
		e.mu.Unlock()
		return ErrApprovalExpired
	}

	decidedBy := ActorFrom(ctx)
	if decidedBy == "" {
		decidedBy = "anonymous"
	}
	record := pending.Approval
	record.Status, record.DecidedAt, record.DecidedBy, record.Reason = store.ApprovalRejected, &now, decidedBy, cleanReason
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
	e.broadcastEvent(store.ApprovalDecisionEvent(record))
	pending.decision <- approved
	return nil
}

func (e *Executor) invalidateOrExpireApproval(ctx context.Context, approval Approval, status, reason string) {
	if approval.RunID == "" {
		return
	}
	now := time.Now().UTC()
	updated := approval
	updated.Status, updated.DecidedAt, updated.DecidedBy, updated.Reason = status, &now, "system", reason
	persist, cancel := persistenceContext(ctx)
	defer cancel()
	if err := e.store.DecideRunApproval(persist, updated); err == nil && status != store.ApprovalExpired {
		e.broadcastEvent(store.ApprovalDecisionEvent(updated))
	}
}

func (e *Executor) waitForApproval(ctx context.Context, wfID string, task *core.Task, desc ActionDescriptor) (Approval, error) {
	if err := task.WaitForApproval(); err != nil {
		return Approval{}, err
	}
	approval := Approval{
		ID: core.NewID(), RunID: task.RunID, WorkflowID: wfID, TaskID: task.ID,
		TaskName: task.Name, Status: store.ApprovalPending,
		ActionKey: desc.ActionKey, Category: desc.Category, Operation: desc.Operation,
		Destination: desc.Destination, Scope: desc.Scope, Preview: desc.Preview,
		ParamDigest: desc.ParamDigest, RequestedBy: desc.RequestedBy,
		CreatedAt: time.Now().UTC(), ExpiresAt: desc.ExpiresAt,
	}
	pending := &pendingApproval{Approval: approval, ctx: ctx, decision: make(chan bool, 1)}
	record := store.TaskToRecord(wfID, task)
	if task.RunID != "" {
		if err := e.store.SaveApproval(ctx, pending.Approval, record); err != nil {
			return Approval{}, err
		}
	} else if err := e.store.UpdateTask(ctx, record); err != nil {
		return Approval{}, err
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
			now := time.Now().UTC()
			expired.Status, expired.DecidedAt, expired.DecidedBy = store.ApprovalExpired, &now, "system"
			persist, cancel := persistenceContext(ctx)
			defer cancel()
			if err := e.store.DecideRunApproval(persist, expired); err != nil && !errors.Is(err, store.ErrConflict) {
				e.publish(ctx, events.TaskWaitingForApproval, wfID, task.ID, map[string]any{"approvalId": pending.ID, "expirationError": err.Error()})
			}
		}
	}()

	e.broadcastEvent(store.ApprovalTransition(pending.Approval))
	var timer <-chan time.Time
	if pending.ExpiresAt != nil {
		wait := time.Until(*pending.ExpiresAt)
		if wait <= 0 {
			return Approval{}, ErrApprovalExpired
		}
		t := time.NewTimer(wait)
		defer t.Stop()
		timer = t.C
	}
	select {
	case <-ctx.Done():
		return Approval{}, ctx.Err()
	case <-timer:
		return Approval{}, ErrApprovalExpired
	case approved := <-pending.decision:
		if err := ctx.Err(); err != nil {
			return Approval{}, err
		}
		if !approved {
			if pending.ExpiresAt != nil && !time.Now().UTC().Before(*pending.ExpiresAt) {
				return Approval{}, ErrApprovalExpired
			}
			return Approval{}, ErrApprovalRejected
		}
		if err := task.Approve(); err != nil {
			return Approval{}, err
		}
		if err := e.store.UpdateTask(ctx, store.TaskToRecord(wfID, task)); err != nil {
			return Approval{}, err
		}
		return pending.Approval, nil
	}
}
