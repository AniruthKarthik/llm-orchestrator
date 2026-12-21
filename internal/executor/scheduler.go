package executor

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"sync"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

const (
	maxCatchUpSlots = 24
	skipGraceWindow = time.Minute
)

type Scheduler struct {
	store    store.Store
	executor *Executor
	interval time.Duration
	cancel   context.CancelFunc
	wg       sync.WaitGroup
}

func NewScheduler(s store.Store, exec *Executor, interval time.Duration) *Scheduler {
	if interval <= 0 {
		interval = 15 * time.Second
	}
	return &Scheduler{store: s, executor: exec, interval: interval}
}

func (sc *Scheduler) Start(ctx context.Context) {
	runCtx, cancel := context.WithCancel(ctx)
	sc.cancel = cancel
	sc.wg.Add(1)
	go func() {
		defer sc.wg.Done()
		ticker := time.NewTicker(sc.interval)
		defer ticker.Stop()
		for {
			select {
			case <-runCtx.Done():
				return
			case now := <-ticker.C:
				if err := sc.Tick(runCtx, now.UTC()); err != nil && runCtx.Err() == nil {
					slog.Warn("scheduler tick failed", "error", err)
				}
			}
		}
	}()
}

func (sc *Scheduler) Stop() {
	if sc.cancel != nil {
		sc.cancel()
	}
	sc.wg.Wait()
}

// Tick evaluates all enabled schedules due at or before now.
// Exposed directly so tests can step deterministically across DST shifts and outages.
func (sc *Scheduler) Tick(ctx context.Context, now time.Time) error {
	now = now.UTC()
	schedules, err := sc.store.ListSchedules(ctx)
	if err != nil {
		return err
	}
	for _, sched := range schedules {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !sched.Enabled || sched.NextRunAt == nil {
			continue
		}
		if now.Before(*sched.NextRunAt) {
			continue
		}
		if err := sc.processSchedule(ctx, sched, now); err != nil {
			slog.Warn("schedule execution failed", "schedule_id", sched.ID, "error", err)
		}
	}
	return nil
}

func (sc *Scheduler) computeDueSlots(sched store.ScheduleRecord, now time.Time) ([]time.Time, time.Time, error) {
	loc, err := time.LoadLocation(sched.Timezone)
	if err != nil {
		return nil, time.Time{}, err
	}
	var cron CronSchedule
	if sched.Kind == store.ScheduleKindCron {
		cron, err = ParseCron(sched.CronExpr)
		if err != nil {
			return nil, time.Time{}, err
		}
	}
	nextAfter := func(t time.Time) (time.Time, error) {
		if sched.Kind == store.ScheduleKindInterval {
			return t.UTC().Add(time.Duration(sched.IntervalSeconds) * time.Second), nil
		}
		return cron.NextAfter(t, loc)
	}

	slot := sched.NextRunAt.UTC()
	var due []time.Time
	for !slot.After(now) && len(due) < maxCatchUpSlots {
		due = append(due, slot)
		nxt, err := nextAfter(slot)
		if err != nil || !nxt.After(slot) {
			return due, time.Time{}, err
		}
		slot = nxt
	}
	// Ensure nextRunAt is strictly after now even after long outages exceeding maxCatchUpSlots.
	nextFuture := slot
	for !nextFuture.After(now) {
		nxt, err := nextAfter(now)
		if err != nil {
			return due, time.Time{}, err
		}
		nextFuture = nxt
	}
	return due, nextFuture, nil
}

func (sc *Scheduler) processSchedule(ctx context.Context, sched store.ScheduleRecord, now time.Time) error {
	due, nextFuture, err := sc.computeDueSlots(sched, now)
	if err != nil {
		_ = sc.store.UpdateScheduleState(ctx, sched.ID, store.ScheduleStatePatch{
			LastStatus: store.DeliveryFailed,
			LastError:  err.Error(),
		})
		return err
	}
	if len(due) == 0 {
		return nil
	}

	var toRun []time.Time
	var toSkip []time.Time
	switch sched.MissedPolicy {
	case store.MissedCatchUpAll:
		toRun = due
	case store.MissedCatchUpOne:
		if len(due) > 1 {
			toSkip = due[:len(due)-1]
		}
		toRun = []time.Time{due[len(due)-1]}
	default: // "skip"
		if len(due) > 1 {
			toSkip = due[:len(due)-1]
		}
		latest := due[len(due)-1]
		if now.Sub(latest) > skipGraceWindow && len(due) > 1 {
			toSkip = due
		} else {
			toRun = []time.Time{latest}
		}
	}

	for _, s := range toSkip {
		_, _ = sc.store.RecordScheduleDelivery(ctx, store.ScheduleDelivery{
			ID:           fmt.Sprintf("sd-%s-%d", sched.ID, s.Unix()),
			ScheduleID:   sched.ID,
			ScheduledFor: s,
			Status:       store.DeliverySkippedMissed,
			CursorBefore: sched.PollCursor,
		})
	}

	// Persist next_run_at strictly ahead of now before dispatching runs so restarts cannot replay the batch.
	nextPtr := nextFuture
	if err := sc.store.UpdateScheduleState(ctx, sched.ID, store.ScheduleStatePatch{
		HasNextRun: true,
		NextRunAt:  &nextPtr,
	}); err != nil {
		return err
	}

	cursor := sched.PollCursor
	for _, slot := range toRun {
		del, err := sc.runSlot(ctx, sched, slot, cursor)
		if err != nil {
			slog.Warn("scheduled slot failed", "schedule_id", sched.ID, "slot", slot, "error", err)
		}
		if del.CursorAfter != "" {
			cursor = del.CursorAfter
		}
	}
	return nil
}

// TriggerNow runs a schedule immediately outside its cron/interval cadence.
func (sc *Scheduler) TriggerNow(ctx context.Context, scheduleID string, now time.Time) (store.ScheduleDelivery, error) {
	sched, err := sc.store.GetSchedule(ctx, scheduleID)
	if err != nil {
		return store.ScheduleDelivery{}, err
	}
	return sc.runSlot(ctx, sched, now.UTC(), sched.PollCursor)
}

func (sc *Scheduler) runSlot(ctx context.Context, sched store.ScheduleRecord, slot time.Time, cursorBefore string) (store.ScheduleDelivery, error) {
	deliveryID := fmt.Sprintf("sd-%s-%d", sched.ID, slot.Unix())
	runID := fmt.Sprintf("sched-%s-%d", sched.ID, slot.Unix())
	del := store.ScheduleDelivery{
		ID:           deliveryID,
		ScheduleID:   sched.ID,
		ScheduledFor: slot,
		RunID:        runID,
		Status:       store.DeliveryTriggered,
		CursorBefore: cursorBefore,
	}
	fresh, err := sc.store.RecordScheduleDelivery(ctx, del)
	if err != nil {
		return del, err
	}
	if !fresh {
		return del, nil
	}

	wfRec, err := sc.store.GetWorkflow(ctx, sched.WorkflowID)
	if err != nil {
		return sc.failDelivery(ctx, sched.ID, del, fmt.Errorf("workflow %s not found: %w", sched.WorkflowID, err))
	}
	tasks, err := sc.store.GetWorkflowTasks(ctx, sched.WorkflowID)
	if err != nil {
		return sc.failDelivery(ctx, sched.ID, del, err)
	}
	wf := store.RecordToWorkflow(wfRec, tasks)
	wf.RunID = runID
	wf.Status = core.WorkflowPending
	wf.StartedAt = nil
	wf.FinishedAt = nil
	// Reset cloned workflow tasks to PENDING for each fresh scheduled run.
	for _, t := range wf.Tasks {
		t.RunID = runID
		t.Status = core.TaskPending
		t.Attempt = 0
		t.Error = ""
		t.SkipReason = ""
		t.Output = nil
		t.StartedAt = nil
		t.FinishedAt = nil
		if t.Input == nil {
			t.Input = map[string]any{}
		}
		if len(t.Dependencies) == 0 || t.Name == "imap.poll" {
			maps.Copy(t.Input, sched.Input)
			if cursorBefore != "" {
				t.Input["cursor"] = cursorBefore
			}
		}
	}

	var res *Reservation
	if sched.OverlapPolicy == store.ScheduleOverlapQueue {
		res, err = sc.executor.ReserveExecution(ctx, wf.ID)
	} else {
		res, err = sc.executor.Reserve(ctx, wf.ID)
	}
	if err != nil {
		if errors.Is(err, store.ErrConflict) {
			del.Status = store.DeliverySkippedOverlap
			del.Error = "previous workflow run still active"
			_ = sc.store.UpdateScheduleDelivery(ctx, del.ID, "", del.Status, del.Error, "")
			_ = sc.store.UpdateScheduleState(ctx, sched.ID, store.ScheduleStatePatch{
				LastRunAt:  &slot,
				LastStatus: del.Status,
				LastError:  del.Error,
			})
			return del, nil
		}
		return sc.failDelivery(ctx, sched.ID, del, err)
	}
	defer res.Release()

	if _, err := res.PrepareRun(ctx, runID, wf); err != nil {
		return sc.failDelivery(ctx, sched.ID, del, err)
	}
	runErr := res.Execute(wf)

	cursorAfter := ""
	for _, t := range wf.Tasks {
		if cur, ok := t.Output["cursor"].(string); ok && cur != "" {
			cursorAfter = cur
		}
	}
	if runErr != nil {
		del.Status = store.DeliveryFailed
		del.Error = runErr.Error()
		del.CursorAfter = cursorAfter
		_ = sc.store.UpdateScheduleDelivery(ctx, del.ID, runID, del.Status, del.Error, cursorAfter)
		_ = sc.store.UpdateScheduleState(ctx, sched.ID, store.ScheduleStatePatch{
			LastRunAt:  &slot,
			LastStatus: del.Status,
			LastError:  del.Error,
			SetCursor:  cursorAfter != "",
			PollCursor: cursorAfter,
		})
		return del, runErr
	}

	del.Status = store.DeliveryCompleted
	del.CursorAfter = cursorAfter
	_ = sc.store.UpdateScheduleDelivery(ctx, del.ID, runID, del.Status, "", cursorAfter)
	_ = sc.store.UpdateScheduleState(ctx, sched.ID, store.ScheduleStatePatch{
		LastRunAt:  &slot,
		LastStatus: del.Status,
		LastError:  "",
		SetCursor:  cursorAfter != "",
		PollCursor: cursorAfter,
	})
	return del, nil
}

func (sc *Scheduler) failDelivery(ctx context.Context, schedID string, del store.ScheduleDelivery, err error) (store.ScheduleDelivery, error) {
	now := del.ScheduledFor
	del.Status = store.DeliveryFailed
	del.Error = err.Error()
	_ = sc.store.UpdateScheduleDelivery(ctx, del.ID, del.RunID, del.Status, del.Error, "")
	_ = sc.store.UpdateScheduleState(ctx, schedID, store.ScheduleStatePatch{
		LastRunAt:  &now,
		LastStatus: del.Status,
		LastError:  del.Error,
	})
	return del, err
}
