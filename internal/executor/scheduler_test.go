package executor

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/agents"
	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func TestCronDSTSpringForwardAndFallBack(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	cron, err := ParseCron("30 2 * * *")
	if err != nil {
		t.Fatal(err)
	}
	// 2026-03-08 02:30 does not exist in America/New_York (spring forward skips 02:00 -> 03:00 EDT).
	beforeSpring := time.Date(2026, 3, 7, 12, 0, 0, 0, ny)
	nxt, err := cron.NextAfter(beforeSpring, ny)
	if err != nil {
		t.Fatal(err)
	}
	gotLocal := nxt.In(ny)
	if gotLocal.Month() != 3 || gotLocal.Day() != 9 || gotLocal.Hour() != 2 || gotLocal.Minute() != 30 {
		t.Fatalf("expected spring-forward gap skipped to 2026-03-09 02:30 EDT, got %v", gotLocal)
	}

	// 2026-11-01 01:30 occurs twice (EDT then EST); NextAfter must fire strictly once per wall-clock date.
	cronFall, err := ParseCron("30 1 * * *")
	if err != nil {
		t.Fatal(err)
	}
	beforeFall := time.Date(2026, 11, 1, 0, 0, 0, 0, ny) // 04:00 UTC
	first, err := cronFall.NextAfter(beforeFall, ny)
	if err != nil {
		t.Fatal(err)
	}
	second, err := cronFall.NextAfter(first, ny)
	if err != nil {
		t.Fatal(err)
	}
	if first.In(ny).Day() != 1 || second.In(ny).Day() != 2 {
		t.Fatalf("expected fall-back 01:30 once on Nov 1 and next on Nov 2, got first=%v second=%v", first.In(ny), second.In(ny))
	}
}

type schedTestWorker func(context.Context, *ExecutionContext, *core.Task) (map[string]any, error)

func (f schedTestWorker) Execute(ctx context.Context, execCtx *ExecutionContext, task *core.Task) (map[string]any, error) {
	return f(ctx, execCtx, task)
}

func TestLongScheduleDoesNotBlockUnrelatedSchedule(t *testing.T) {
	t.Run("memory", func(t *testing.T) { checkUnrelatedScheduleProgress(t, store.NewMemoryStore()) })
	t.Run("postgres", func(t *testing.T) { checkUnrelatedScheduleProgress(t, newExecutorPostgresTestStore(t)) })
}

func checkUnrelatedScheduleProgress(t *testing.T, s store.Store) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	exec := newLifecycleExecutor(s, nil)
	started := make(chan struct{})
	canceled := make(chan struct{})
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	if err := exec.registry.Register("slow", schedTestWorker(func(ctx context.Context, _ *ExecutionContext, _ *core.Task) (map[string]any, error) {
		close(started)
		<-ctx.Done()
		close(canceled)
		<-release
		return nil, ctx.Err()
	})); err != nil {
		t.Fatal(err)
	}
	if err := exec.registry.Register("fast", schedTestWorker(func(_ context.Context, _ *ExecutionContext, _ *core.Task) (map[string]any, error) {
		return map[string]any{"cursor": "next"}, nil
	})); err != nil {
		t.Fatal(err)
	}

	slot := time.Now().UTC().Truncate(time.Second)
	seed := func(id string) {
		t.Helper()
		task := core.NewTask("step", id, id, "", nil, nil)
		wf := testWorkflow(t, id, task)
		def := store.Definition{Workflow: store.WorkflowToRecord(wf), Tasks: []store.TaskRecord{store.TaskToRecord(id, task)}}
		if err := s.SaveDefinition(ctx, def, false); err != nil {
			t.Fatal(err)
		}
		if _, err := s.PutSchedule(ctx, store.ScheduleRecord{
			ID: id, WorkflowID: id, Kind: store.ScheduleKindInterval, IntervalSeconds: 60,
			Timezone: "UTC", Enabled: true, MissedPolicy: store.MissedCatchUpAll,
			OverlapPolicy: store.ScheduleOverlapSkip, NextRunAt: &slot,
			ExecutionIdentity: store.AdmissionIdentity{MemberID: "owner", KeyDigest: "owner"},
		}); err != nil {
			t.Fatal(err)
		}
	}
	seed("slow")
	sc := NewScheduler(s, exec, 5*time.Millisecond)
	sc.Start(t.Context())
	defer sc.Stop()
	defer unblock()

	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("slow scheduled workflow did not start")
	}
	slow, err := s.GetScheduleDelivery(ctx, "slow", slot)
	if err != nil || slow.Status != store.DeliveryTriggered || slow.RunID == "" {
		t.Fatalf("slow workflow started without a durable admission: %+v, %v", slow, err)
	}

	// The fast schedule first becomes visible on a later tick, while slow is still running.
	seed("fast")
	poll := time.NewTicker(5 * time.Millisecond)
	defer poll.Stop()
	for {
		fast, err := s.GetSchedule(ctx, "fast")
		if err == nil && fast.LastStatus == store.DeliveryCompleted {
			if fast.PollCursor != "next" || fast.NextRunAt == nil || !fast.NextRunAt.Equal(slot.Add(time.Minute)) {
				t.Fatalf("unexpected fast schedule state: %+v", fast)
			}
			break
		}
		select {
		case <-poll.C:
		case <-ctx.Done():
			t.Fatal("unrelated schedule did not complete while the slow workflow was blocked")
		}
	}

	stopped := make(chan struct{})
	go func() {
		sc.Stop()
		close(stopped)
	}()
	select {
	case <-canceled:
	case <-ctx.Done():
		t.Fatal("Stop did not cancel the slow workflow")
	}
	select {
	case <-stopped:
		t.Fatal("Stop returned while the slow workflow was still blocked")
	case <-time.After(25 * time.Millisecond):
	}
	unblock()
	select {
	case <-stopped:
	case <-ctx.Done():
		t.Fatal("Stop did not return after the slow workflow finished")
	}
	run, err := s.GetRun(ctx, slow.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status == store.RunQueued || run.Status == store.RunRunning {
		t.Fatalf("Stop returned before run %s settled: %s", run.ID, run.Status)
	}
}

func TestSchedulerOutagePoliciesOverlapAndCursorSurvivalAcrossRestart(t *testing.T) {
	ctx := t.Context()
	s := store.NewMemoryStore()
	wr := NewWorkerRegistry()
	var runs atomic.Int32
	var seenCursors []string
	if err := wr.Register("poll.step", schedTestWorker(func(_ context.Context, _ *ExecutionContext, task *core.Task) (map[string]any, error) {
		n := runs.Add(1)
		cur, _ := task.Input["cursor"].(string)
		seenCursors = append(seenCursors, cur)
		return map[string]any{"cursor": fmt.Sprintf("42:%d", n)}, nil
	})); err != nil {
		t.Fatal(err)
	}
	if err := wr.Register("fail.step", schedTestWorker(func(_ context.Context, _ *ExecutionContext, _ *core.Task) (map[string]any, error) {
		return nil, fmt.Errorf("simulated upstream failure")
	})); err != nil {
		t.Fatal(err)
	}

	exec := NewExecutor(wr, agents.NewAgentRegistry(), core.NewMemoryRegistry(), core.NewToolRegistry(), core.NewToolPolicy(), events.NewEventBus(32), s)

	saveWF := func(id, worker string) {
		wf := testWorkflow(t, id, core.NewTask("t1", id, worker, "", nil, nil))
		if err := s.SaveWorkflow(ctx, store.WorkflowToRecord(wf)); err != nil {
			t.Fatal(err)
		}
		if err := s.SaveTask(ctx, store.TaskToRecord(id, wf.Tasks["t1"])); err != nil {
			t.Fatal(err)
		}
	}
	saveWF("wf-poll", "poll.step")
	saveWF("wf-fail", "fail.step")

	// Start at 10:00 UTC, simulate 3-hour outage until 12:30 UTC (slots: 10:00, 11:00, 12:00).
	t10 := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	t1230 := time.Date(2026, 6, 1, 12, 30, 0, 0, time.UTC)

	seed := func(id, wfID, missed string) {
		next := t10
		if _, err := s.PutSchedule(ctx, store.ScheduleRecord{
			ID: id, WorkflowID: wfID, Kind: store.ScheduleKindCron, CronExpr: "0 * * * *",
			Timezone: "UTC", Enabled: true, MissedPolicy: missed, OverlapPolicy: store.ScheduleOverlapSkip,
			NextRunAt: &next, ExecutionIdentity: store.AdmissionIdentity{MemberID: "owner", KeyDigest: "owner"},
		}); err != nil {
			t.Fatal(err)
		}
	}
	seed("sc-skip", "wf-poll", store.MissedSkip)
	seed("sc-one", "wf-poll", store.MissedCatchUpOne)
	seed("sc-all", "wf-poll", store.MissedCatchUpAll)
	seed("sc-fail", "wf-fail", store.MissedCatchUpOne)

	// 1. skip: 3 skipped, 0 triggered.
	sc1 := NewScheduler(s, exec, time.Minute)
	if err := sc1.Tick(ctx, t1230); err != nil {
		t.Fatal(err)
	}
	skipDels, _ := s.ListScheduleDeliveries(ctx, "sc-skip", 10)
	if len(skipDels) != 3 || skipDels[0].Status != store.DeliverySkippedMissed {
		t.Fatalf("sc-skip expected 3 SKIPPED_MISSED, got %+v", skipDels)
	}
	oneDels, _ := s.ListScheduleDeliveries(ctx, "sc-one", 10)
	if len(oneDels) != 3 || oneDels[0].Status != store.DeliveryCompleted || oneDels[1].Status != store.DeliverySkippedMissed {
		t.Fatalf("sc-one expected 1 COMPLETED + 2 SKIPPED_MISSED, got %+v", oneDels)
	}
	allDels, _ := s.ListScheduleDeliveries(ctx, "sc-all", 10)
	if len(allDels) != 3 || allDels[0].Status != store.DeliveryCompleted || allDels[2].Status != store.DeliveryCompleted {
		t.Fatalf("sc-all expected 3 COMPLETED, got %+v", allDels)
	}
	failDels, _ := s.ListScheduleDeliveries(ctx, "sc-fail", 10)
	if len(failDels) != 3 || failDels[0].Status != store.DeliveryFailed || failDels[0].Error == "" {
		t.Fatalf("sc-fail expected visible FAILED delivery, got %+v", failDels)
	}

	// 2. Restart scheduler (new instance) and confirm persisted pollCursor survives into next tick.
	beforeRestart, _ := s.GetSchedule(ctx, "sc-all")
	if beforeRestart.PollCursor == "" {
		t.Fatalf("expected persisted pollCursor before restart, got %+v", beforeRestart)
	}
	sc2 := NewScheduler(s, exec, time.Minute)
	t1300 := time.Date(2026, 6, 1, 13, 0, 0, 0, time.UTC)
	if err := sc2.Tick(ctx, t1300); err != nil {
		t.Fatal(err)
	}
	foundPersisted := false
	for _, c := range seenCursors {
		if c == beforeRestart.PollCursor {
			foundPersisted = true
		}
	}
	if !foundPersisted {
		t.Fatalf("expected restarted scheduler to pass persisted cursor %q into poll.step, saw %v", beforeRestart.PollCursor, seenCursors)
	}

	// 3. Re-ticking same instant produces zero duplicate runs.
	beforeCount := runs.Load()
	if err := sc2.Tick(ctx, t1300); err != nil {
		t.Fatal(err)
	}
	if runs.Load() != beforeCount {
		t.Fatalf("duplicate run fired on repeated tick: before=%d after=%d", beforeCount, runs.Load())
	}

	// 4. Overlap skip policy records SKIPPED_OVERLAP when workflow reservation is busy.
	res, err := exec.Reserve(ctx, "wf-poll")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Release()
	t1400 := time.Date(2026, 6, 1, 14, 0, 0, 0, time.UTC)
	if err := sc2.Tick(ctx, t1400); err != nil {
		t.Fatal(err)
	}
	allAfter, _ := s.ListScheduleDeliveries(ctx, "sc-all", 10)
	if allAfter[0].Status != store.DeliverySkippedOverlap {
		t.Fatalf("expected SKIPPED_OVERLAP while workflow active, got %+v", allAfter[0])
	}
	res.Release()
	seed("sc-one-long", "wf-poll", store.MissedCatchUpOne)
	longOutage := t10.Add(30 * time.Hour)
	if err := sc2.Tick(ctx, longOutage); err != nil {
		t.Fatal(err)
	}
	longSchedule, err := s.GetSchedule(ctx, "sc-one-long")
	if err != nil || longSchedule.NextRunAt == nil || !longSchedule.NextRunAt.After(longOutage) {
		t.Fatalf("long catch-up left another overdue batch: next=%v, now=%v, err=%v", longSchedule.NextRunAt, longOutage, err)
	}

}

type interruptedScheduleStore struct {
	store.Store
	failAdmission atomic.Bool
	failOutcome   atomic.Bool
}

func (s *interruptedScheduleStore) CreateRun(ctx context.Context, run store.RunRecord, tasks []store.TaskRecord, artifacts []store.ArtifactRecord) error {
	if s.failAdmission.Swap(false) {
		return store.ErrUnavailable
	}
	return s.Store.CreateRun(ctx, run, tasks, artifacts)
}

func (s *interruptedScheduleStore) CommitScheduleOutcome(ctx context.Context, d store.ScheduleDelivery, updatedAt time.Time, next *time.Time) error {
	if s.failOutcome.Swap(false) {
		return store.ErrUnavailable
	}
	return s.Store.CommitScheduleOutcome(ctx, d, updatedAt, next)
}

func TestScheduledAdmissionSurvivesInterruption(t *testing.T) {
	t.Run("memory", func(t *testing.T) { checkScheduledAdmission(t, store.NewMemoryStore()) })
	t.Run("postgres", func(t *testing.T) { checkScheduledAdmission(t, newExecutorPostgresTestStore(t)) })
}

func checkScheduledAdmission(t *testing.T, db store.Store) {
	t.Helper()
	ctx := t.Context()
	backend := &interruptedScheduleStore{Store: db}
	wr := NewWorkerRegistry()
	var calls atomic.Int32
	var inputs []string
	bus := events.NewEventBus(32)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := bus.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	})
	exec := NewExecutor(wr, agents.NewAgentRegistry(), core.NewMemoryRegistry(), core.NewToolRegistry(), core.NewToolPolicy(), bus, backend)
	wf := testWorkflow(t, "scheduled-workflow", core.NewTask("poll", "scheduled-workflow", "poll.step", "", nil, nil))
	if err := db.SaveDefinition(ctx, store.Definition{Workflow: store.WorkflowToRecord(wf), Tasks: []store.TaskRecord{store.TaskToRecord(wf.ID, wf.Tasks["poll"])}}, false); err != nil {
		t.Fatal(err)
	}
	if err := wr.Register("poll.step", schedTestWorker(func(_ context.Context, _ *ExecutionContext, task *core.Task) (map[string]any, error) {
		cur, _ := task.Input["cursor"].(string)
		inputs = append(inputs, cur)
		return map[string]any{"cursor": fmt.Sprintf("fetch-%d", calls.Add(1))}, nil
	})); err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	if _, err := db.PutSchedule(ctx, store.ScheduleRecord{
		ID: "poll", WorkflowID: wf.ID, Kind: store.ScheduleKindInterval, IntervalSeconds: 60, Enabled: true,
		CreatedBy: "owner", NextRunAt: &start, PollCursor: "prior",
		ExecutionIdentity: store.AdmissionIdentity{MemberID: "owner", KeyDigest: "owner"},
	}); err != nil {
		t.Fatal(err)
	}
	scheduler := NewScheduler(backend, exec, time.Minute)
	backend.failAdmission.Store(true)
	if err := scheduler.Tick(ctx, start); err != nil {
		t.Fatal(err)
	}
	s, err := db.GetSchedule(ctx, "poll")
	if err != nil || s.NextRunAt == nil || !s.NextRunAt.Equal(start) || s.PollCursor != "prior" {
		t.Errorf("state after admission failure = %+v, err = %v", s, err)
	}
	deliveries, err := db.ListScheduleDeliveries(ctx, "poll", 10)
	if err != nil || len(deliveries) != 0 {
		t.Errorf("premature deliveries = %+v, err = %v", deliveries, err)
	}
	if err := scheduler.Tick(ctx, start); err != nil {
		t.Fatal(err)
	}
	s, err = db.GetSchedule(ctx, "poll")
	if err != nil || s.NextRunAt == nil || !s.NextRunAt.Equal(start.Add(time.Minute)) || s.PollCursor != "fetch-1" {
		t.Errorf("state after retry = %+v, err = %v", s, err)
	}
	deliveries, err = db.ListScheduleDeliveries(ctx, "poll", 10)
	if err != nil || len(deliveries) != 1 || deliveries[0].RunID == "" || deliveries[0].Status != store.DeliveryCompleted || calls.Load() != 1 {
		t.Fatalf("deliveries after retry = %+v, calls = %d, err = %v", deliveries, calls.Load(), err)
	}
	actor := store.AdmissionIdentity{MemberID: "owner", KeyDigest: "owner"}
	backend.failOutcome.Store(true)
	manual, err := scheduler.TriggerNow(ctx, "poll", start.Add(time.Second), actor)
	if err == nil || manual.RunID == "" {
		t.Fatalf("expected lost manual disposition for an admitted run: %+v, err = %v", manual, err)
	}
	if err := scheduler.Tick(ctx, start.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	recovered, err := db.GetScheduleDelivery(ctx, "poll", start.Add(time.Second))
	if err != nil || recovered.Status != store.DeliveryCompleted || recovered.RunID != manual.RunID || calls.Load() != 2 {
		t.Errorf("recovered manual delivery = %+v, calls = %d, err = %v", recovered, calls.Load(), err)
	}

	backend.failOutcome.Store(true)
	third, err := scheduler.TriggerNow(ctx, "poll", start.Add(3*time.Second), actor)
	if err == nil || third.RunID == "" {
		t.Fatalf("expected another admitted run with a lost disposition: %+v, err = %v", third, err)
	}
	fourth, err := scheduler.TriggerNow(ctx, "poll", start.Add(4*time.Second), actor)
	if err != nil || fourth.Status != store.DeliveryCompleted || len(inputs) != 4 || inputs[3] != "fetch-3" {
		t.Fatalf("subsequent manual run = %+v, inputs = %v, err = %v", fourth, inputs, err)
	}

	current, err := db.GetSchedule(ctx, "poll")
	if err != nil {
		t.Fatal(err)
	}
	current.Name, current.KeepCadence = "Re-enrolled", true
	later := start.Add(2 * time.Hour)
	current.NextRunAt = &later
	reEnrolled, err := db.PutSchedule(ctx, current)
	if err != nil || reEnrolled.NextRunAt == nil || !reEnrolled.NextRunAt.Equal(start.Add(time.Minute)) {
		t.Fatalf("re-enrollment changed due slot: next = %v, err = %v", reEnrolled.NextRunAt, err)
	}
	release, err := scheduler.acquireSchedule(ctx, "poll", false)
	if err != nil || release == nil {
		t.Fatalf("test could not acquire schedule: %v", err)
	}
	defer release()
	skip, err := scheduler.TriggerNow(ctx, "poll", start.Add(5*time.Second), actor)
	if err != nil || skip.Status != store.DeliverySkippedOverlap || skip.RunID != "" {
		t.Fatalf("busy schedule outcome = %+v, err = %v", skip, err)
	}

}

type fixedScheduleRunStore struct {
	store.Store
	detail store.RunDetail
}

func (s fixedScheduleRunStore) GetRun(context.Context, string) (store.RunDetail, error) {
	return s.detail, nil
}

func TestScheduleCursorRequiresSuccessfulDesignatedPoll(t *testing.T) {
	poll := store.TaskRecord{ID: "poll", Name: "imap.poll", Status: string(core.TaskCompleted), Output: map[string]any{"cursor": "fetched"}}
	follower := store.TaskRecord{ID: "follower", Name: "process", Status: string(core.TaskCompleted), Output: map[string]any{"cursor": "unrelated"}}
	for _, scenario := range []struct {
		status string
		cursor string
	}{
		{store.RunFailed, ""},
		{store.RunInterrupted, ""},
		{store.RunCompleted, "fetched"},
	} {
		t.Run(scenario.status, func(t *testing.T) {
			s := fixedScheduleRunStore{detail: store.RunDetail{
				RunRecord: store.RunRecord{Status: scenario.status, Definition: store.Definition{Tasks: []store.TaskRecord{poll, follower}}},
				Tasks:     []store.TaskRecord{poll, follower},
			}}
			outcome, err := NewScheduler(s, nil, time.Minute).readScheduleOutcome(t.Context(), store.ScheduleDelivery{Status: store.DeliveryTriggered, RunID: "run"})
			if err != nil || outcome.CursorAfter != scenario.cursor {
				t.Fatalf("cursor = %q, want %q, err = %v", outcome.CursorAfter, scenario.cursor, err)
			}
		})
	}
}
