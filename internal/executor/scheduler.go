package executor

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"sort"
	"sync"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/observer"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

const (
	maxCatchUpSlots                 = 24
	skipGraceWindow                 = time.Minute
	maxConcurrentScheduledWorkflows = 4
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
	sc.wg.Go(func() { sc.run(runCtx) })
}

func (sc *Scheduler) run(ctx context.Context) {
	ticker := time.NewTicker(sc.interval)
	defer ticker.Stop()
	var workers sync.WaitGroup
	defer workers.Wait()

	var mu sync.Mutex
	running := make(map[string]struct{})
	lastDispatched := ""
	for {
		var now time.Time
		select {
		case <-ctx.Done():
			return
		case now = <-ticker.C:
			now = now.UTC()
		}
		due, err := sc.dueSchedules(ctx, now)
		if err != nil {
			if ctx.Err() == nil {
				slog.Warn("scheduler tick failed", "error", err)
			}
			continue
		}

		byWorkflow := make(map[string][]store.ScheduleRecord)
		for _, sched := range due {
			byWorkflow[sched.WorkflowID] = append(byWorkflow[sched.WorkflowID], sched)
		}

		// Resume after the last dispatch so a consistently due schedule cannot
		// keep later IDs from getting a slot when the workspace is at capacity.
		sort.Slice(due, func(i, j int) bool { return due[i].ID < due[j].ID })
		first := sort.Search(len(due), func(i int) bool { return due[i].ID > lastDispatched })
		for i := range due {
			if ctx.Err() != nil {
				return
			}
			sched := due[(first+i)%len(due)]
			batch, ok := byWorkflow[sched.WorkflowID]
			if !ok {
				continue
			}
			delete(byWorkflow, sched.WorkflowID)
			mu.Lock()
			if len(running) >= maxConcurrentScheduledWorkflows {
				mu.Unlock()
				break
			}
			// Preserve serial dispatch for schedules of the same workflow.
			if _, active := running[sched.WorkflowID]; active {
				mu.Unlock()
				continue
			}
			running[sched.WorkflowID] = struct{}{}
			mu.Unlock()
			lastDispatched = sched.ID

			workers.Go(func() {
				defer func() {
					mu.Lock()
					delete(running, sched.WorkflowID)
					mu.Unlock()
				}()
				for _, sched := range batch {
					if ctx.Err() != nil {
						return
					}
					sc.runSchedule(ctx, sched, now)
				}
			})
		}
	}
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
	due, err := sc.dueSchedules(ctx, now)
	if err != nil {
		return err
	}
	for _, sched := range due {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		sc.runSchedule(ctx, sched, now)
	}
	return nil
}

// dueSchedules retains the store's schedule ID ordering.
func (sc *Scheduler) dueSchedules(ctx context.Context, now time.Time) ([]store.ScheduleRecord, error) {
	schedules, err := sc.store.ListSchedules(ctx)
	if err != nil {
		return nil, err
	}
	pending, err := sc.store.PendingScheduleDeliveries(ctx, "")
	if err != nil {
		return nil, err
	}
	hasPending := make(map[string]bool)
	for _, delivery := range pending {
		hasPending[delivery.ScheduleID] = true
	}
	due := schedules[:0]
	for _, sched := range schedules {
		if hasPending[sched.ID] || (sched.Enabled && sched.NextRunAt != nil && !now.Before(*sched.NextRunAt)) {
			due = append(due, sched)
		}
	}
	return due, nil
}

func (sc *Scheduler) runSchedule(ctx context.Context, sched store.ScheduleRecord, now time.Time) {
	if err := sc.advanceSchedule(ctx, sched, now); err != nil && ctx.Err() == nil {
		slog.Warn("schedule execution failed", "schedule_id", sched.ID, "error", err)
	}
}

// A schedule has one owner producing or settling its polling cursor.
func (sc *Scheduler) acquireSchedule(ctx context.Context, id string, wait bool) (func(), error) {
	gate := make(chan struct{})
	for {
		active, busy := sc.executor.activeSchedules.LoadOrStore(id, gate)
		if !busy {
			return func() {
				sc.executor.activeSchedules.Delete(id)
				close(gate)
			}, nil
		}
		if !wait {
			return nil, nil
		}
		select {
		case <-active.(chan struct{}):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (sc *Scheduler) advanceSchedule(ctx context.Context, candidate store.ScheduleRecord, now time.Time) error {
	release, err := sc.acquireSchedule(ctx, candidate.ID, false)
	if err != nil || release == nil {
		return err
	}
	defer release()
	sched, err := sc.store.GetSchedule(ctx, candidate.ID)
	if err != nil || sched.WorkflowID != candidate.WorkflowID {
		return err
	}
	// A scan can race with settlement or a manual trigger. Load pending
	// deliveries under the same ownership used to advance the cursor.
	pending, err := sc.store.PendingScheduleDeliveries(ctx, sched.ID)
	if err != nil {
		return err
	}
	sched, waiting, err := sc.reconcileSchedule(ctx, sched, now, pending, false)
	if err != nil || waiting || sched.WorkflowID != candidate.WorkflowID {
		return err
	}
	if !sched.Enabled || sched.NextRunAt == nil || now.Before(*sched.NextRunAt) {
		return nil
	}
	return sc.processSchedule(ctx, sched, now)
}

func (sc *Scheduler) reconcileSchedule(ctx context.Context, sched store.ScheduleRecord, now time.Time, pending []store.ScheduleDelivery, manual bool) (store.ScheduleRecord, bool, error) {
	for _, d := range pending {
		var next *time.Time
		if sched.Enabled && sched.NextRunAt != nil && sched.NextRunAt.Equal(d.ScheduledFor) {
			if !manual {
				continue // The cadence pass will settle the due slot.
			}
			due, following, err := sc.computeDueSlots(sched, now)
			if err != nil {
				return sched, false, err
			}
			if len(due) == 0 {
				return sched, true, nil
			}
			if len(due) > 1 {
				following = due[1]
			}
			next = &following
		}
		outcome, err := sc.readScheduleOutcome(ctx, d)
		if err != nil || outcome.Status == store.DeliveryTriggered {
			return sched, true, err
		}
		if err := sc.store.CommitScheduleOutcome(ctx, outcome, sched.UpdatedAt, next); err != nil {
			return sched, false, err
		}
		sched, err = sc.store.GetSchedule(ctx, sched.ID)
		if err != nil {
			return sched, false, err
		}
	}
	return sched, false, nil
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
	if !slot.After(now) {
		// Persist this jump only after the bounded batch has a disposition.
		slot, err = nextAfter(now)
	}
	return due, slot, err
}

func (sc *Scheduler) processSchedule(ctx context.Context, sched store.ScheduleRecord, now time.Time) error {
	workflowID := sched.WorkflowID
	due, nextSlot, err := sc.computeDueSlots(sched, now)
	if err != nil || len(due) == 0 {
		return err
	}

	skipCount := 0
	if sched.MissedPolicy != store.MissedCatchUpAll {
		skipCount = len(due) - 1
		if sched.MissedPolicy == store.MissedSkip && skipCount > 0 && now.Sub(due[skipCount]) > skipGraceWindow {
			skipCount++
		}
	}
	for i, slot := range due {
		next := nextSlot
		if i+1 < len(due) {
			next = due[i+1]
		}
		if sched.WorkflowID != workflowID || !sched.Enabled || sched.NextRunAt == nil || !sched.NextRunAt.Equal(slot) {
			return nil
		}
		del, err := sc.runSlot(ctx, sched, slot, nil, i < skipCount)
		if err != nil {
			return err
		}
		if del.Status == store.DeliveryTriggered {
			return nil
		}
		if err := sc.store.CommitScheduleOutcome(ctx, del, sched.UpdatedAt, &next); err != nil {
			return err
		}
		if i+1 < len(due) {
			sched, err = sc.store.GetSchedule(ctx, sched.ID)
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// TriggerNow runs a schedule immediately under the authenticated caller's authority.
func (sc *Scheduler) TriggerNow(ctx context.Context, scheduleID string, now time.Time, actor store.AdmissionIdentity) (store.ScheduleDelivery, error) {
	sched, err := sc.store.GetSchedule(ctx, scheduleID)
	if err != nil {
		return store.ScheduleDelivery{}, err
	}
	if actor.MemberID == "" {
		return store.ScheduleDelivery{}, store.ErrAdmissionActor
	}
	now = now.UTC().Truncate(time.Microsecond)
	release, err := sc.acquireSchedule(ctx, sched.ID, sched.OverlapPolicy == store.ScheduleOverlapQueue)
	if err != nil {
		return store.ScheduleDelivery{}, err
	}
	if release == nil {
		return sc.skipManualOverlap(ctx, sched, now)
	}
	defer release()
	sched, err = sc.store.GetSchedule(ctx, sched.ID)
	if err != nil {
		return store.ScheduleDelivery{}, err
	}
	pending, err := sc.store.PendingScheduleDeliveries(ctx, sched.ID)
	if err != nil {
		return store.ScheduleDelivery{}, err
	}
	sched, waiting, err := sc.reconcileSchedule(ctx, sched, now, pending, true)
	if err != nil {
		return store.ScheduleDelivery{}, err
	}
	if waiting {
		if sched.OverlapPolicy == store.ScheduleOverlapSkip {
			return sc.skipManualOverlap(ctx, sched, now)
		}
		return store.ScheduleDelivery{}, fmt.Errorf("%w: previous schedule run is still recovering", store.ErrConflict)
	}
	del, err := sc.runSlot(ctx, sched, now, &actor, false)
	if err != nil || del.Status == store.DeliveryTriggered {
		return del, err
	}
	persist, cancel := persistenceContext(ctx)
	defer cancel()
	if err := sc.store.CommitScheduleOutcome(persist, del, sched.UpdatedAt, nil); err != nil {
		return del, err
	}
	if del.Status == store.DeliveryFailed {
		return del, errors.New(del.Error)
	}
	return del, nil
}

func newScheduleDelivery(sched store.ScheduleRecord, slot time.Time) store.ScheduleDelivery {
	return store.ScheduleDelivery{
		ID: fmt.Sprintf("sd-%s-%d", sched.ID, slot.UnixMicro()), ScheduleID: sched.ID,
		ScheduledFor: slot, CursorBefore: sched.PollCursor, CreatedAt: time.Now().UTC(),
	}
}

func (sc *Scheduler) skipManualOverlap(ctx context.Context, sched store.ScheduleRecord, slot time.Time) (store.ScheduleDelivery, error) {
	del := newScheduleDelivery(sched, slot)
	del.Status, del.Error = store.DeliverySkippedOverlap, "previous schedule run still active"
	fresh, err := sc.store.RecordScheduleDelivery(ctx, del)
	if err != nil {
		return store.ScheduleDelivery{}, err
	}
	if !fresh {
		return sc.store.GetScheduleDelivery(ctx, sched.ID, slot)
	}
	return del, nil
}

func (sc *Scheduler) runSlot(ctx context.Context, sched store.ScheduleRecord, slot time.Time, manual *store.AdmissionIdentity, missed bool) (store.ScheduleDelivery, error) {
	existing, err := sc.store.GetScheduleDelivery(ctx, sched.ID, slot)
	if err == nil {
		return sc.readScheduleOutcome(ctx, existing)
	}
	if !errors.Is(err, store.ErrNotFound) {
		return store.ScheduleDelivery{}, err
	}
	actor := sched.ExecutionIdentity
	if manual != nil {
		actor = *manual
	}
	if actor.MemberID == "" {
		return store.ScheduleDelivery{}, store.ErrAdmissionActor
	}
	del := newScheduleDelivery(sched, slot)
	if missed {
		del.Status = store.DeliverySkippedMissed
		return del, nil
	}

	var res *Reservation
	if sched.OverlapPolicy == store.ScheduleOverlapQueue {
		res, err = sc.executor.ReserveExecution(ctx, sched.WorkflowID)
	} else {
		res, err = sc.executor.Reserve(ctx, sched.WorkflowID)
	}
	if err != nil {
		if errors.Is(err, store.ErrConflict) && sched.OverlapPolicy == store.ScheduleOverlapSkip {
			del.Status, del.Error = store.DeliverySkippedOverlap, "previous workflow run still active"
			return del, nil
		}
		return store.ScheduleDelivery{}, err
	}
	defer res.Release()

	wfRec, err := sc.store.GetWorkflow(ctx, sched.WorkflowID)
	if err != nil {
		return store.ScheduleDelivery{}, err
	}
	tasks, err := sc.store.GetWorkflowTasks(ctx, sched.WorkflowID)
	if err != nil {
		return store.ScheduleDelivery{}, err
	}
	wf := store.RecordToWorkflow(wfRec, tasks)
	wf.Status, wf.StartedAt, wf.FinishedAt = core.WorkflowPending, nil, nil
	cursorTask := scheduleCursorTask(tasks)
	for _, t := range wf.Tasks {
		t.Status, t.Attempt, t.Error, t.SkipReason = core.TaskPending, 0, "", ""
		t.Output, t.StartedAt, t.FinishedAt = nil, nil, nil
		if len(t.Dependencies) == 0 || t.Name == "imap.poll" {
			if t.Input == nil {
				t.Input = map[string]any{}
			}
			maps.Copy(t.Input, sched.Input)
			if t.ID == cursorTask && sched.PollCursor != "" {
				t.Input["cursor"] = sched.PollCursor
			}
		}
	}

	runID := fmt.Sprintf("sched-%x", sha256.Sum256([]byte(sched.ID+"\x00"+sched.CreatedAt.UTC().Format(time.RFC3339Nano)+"\x00"+slot.UTC().Format(time.RFC3339Nano))))
	admission := store.RunAdmission{Schedule: &store.ScheduleAdmission{
		Delivery: del, ScheduleUpdatedAt: sched.UpdatedAt, ManualActor: manual,
	}}
	run, err := res.PrepareRunWithAdmission(WithActor(ctx, actor.MemberID), runID, wf, admission)
	if err != nil {
		return store.ScheduleDelivery{}, err
	}
	del.RunID, del.Status, del.ScheduleUpdatedAt = run.ID, store.DeliveryTriggered, &sched.UpdatedAt
	if err := res.Execute(wf); err != nil {
		slog.Warn("scheduled workflow returned an error", "schedule_id", sched.ID, "run_id", run.ID, "error", observer.RedactString(err.Error()))
	}
	persist, cancel := persistenceContext(ctx)
	defer cancel()
	return sc.readScheduleOutcome(persist, del)
}

func (sc *Scheduler) readScheduleOutcome(ctx context.Context, del store.ScheduleDelivery) (store.ScheduleDelivery, error) {
	if del.Status != store.DeliveryTriggered {
		return del, nil
	}
	run, err := sc.store.GetRun(ctx, del.RunID)
	if errors.Is(err, store.ErrNotFound) {
		return del, fmt.Errorf("%w: schedule delivery has no admitted run and requires reconciliation", store.ErrConflict)
	}
	if err != nil {
		return del, err
	}
	switch run.Status {
	case store.RunQueued, store.RunRunning:
		return del, nil
	case store.RunCompleted:
		del.Status = store.DeliveryCompleted
		cursorTask := scheduleCursorTask(run.Definition.Tasks)
		for _, t := range run.Tasks {
			if t.ID == cursorTask && t.Status == string(core.TaskCompleted) {
				del.CursorAfter, _ = t.Output["cursor"].(string)
				break
			}
		}
	default:
		del.Status, del.Error = store.DeliveryFailed, observer.RedactString(run.Error)
	}
	return del, nil
}

// A workflow can have only one source of progression for a single schedule cursor.
func scheduleCursorTask(tasks []store.TaskRecord) string {
	if len(tasks) == 1 {
		return tasks[0].ID
	}
	id := ""
	for _, task := range tasks {
		if task.Name == "imap.poll" {
			if id != "" {
				return ""
			}
			id = task.ID
		}
	}
	return id
}
