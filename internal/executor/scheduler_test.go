package executor

import (
	"context"
	"fmt"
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

func TestSchedulerOutagePoliciesOverlapAndCursorSurvivalAcrossRestart(t *testing.T) {
	ctx := t.Context()
	s := store.NewMemoryStore()
	wr := NewWorkerRegistry()
	var runs atomic.Int32
	var seenCursors []string
	wr.Register("poll.step", schedTestWorker(func(_ context.Context, _ *ExecutionContext, task *core.Task) (map[string]any, error) {
		n := runs.Add(1)
		cur, _ := task.Input["cursor"].(string)
		seenCursors = append(seenCursors, cur)
		return map[string]any{"cursor": fmt.Sprintf("42:%d", n)}, nil
	}))
	wr.Register("fail.step", schedTestWorker(func(_ context.Context, _ *ExecutionContext, _ *core.Task) (map[string]any, error) {
		return nil, fmt.Errorf("simulated upstream failure")
	}))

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
			NextRunAt: &next,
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
}
