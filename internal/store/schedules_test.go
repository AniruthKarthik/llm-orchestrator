package store

import (
	"errors"
	"testing"
	"time"
)

func TestScheduleStoreCRUDCursorPreservationDedupAndValidation(t *testing.T) {
	ctx := t.Context()
	s := NewMemoryStore()
	now := time.Now().UTC().Truncate(time.Second)

	// Validation rejects bad id, missing workflow, bad kind, bad interval, bad timezone, bad policies.
	bad := []ScheduleRecord{
		{ID: "", WorkflowID: "wf", Kind: ScheduleKindCron, CronExpr: "* * * * *"},
		{ID: "a/b", WorkflowID: "wf", Kind: ScheduleKindCron, CronExpr: "* * * * *"},
		{ID: "s1", WorkflowID: "", Kind: ScheduleKindCron, CronExpr: "* * * * *"},
		{ID: "s1", WorkflowID: "wf", Kind: "yearly"},
		{ID: "s1", WorkflowID: "wf", Kind: ScheduleKindCron, CronExpr: ""},
		{ID: "s1", WorkflowID: "wf", Kind: ScheduleKindInterval, IntervalSeconds: 0},
		{ID: "s1", WorkflowID: "wf", Kind: ScheduleKindInterval, IntervalSeconds: 30, Timezone: "Invalid/Zone"},
		{ID: "s1", WorkflowID: "wf", Kind: ScheduleKindInterval, IntervalSeconds: 30, MissedPolicy: "explode"},
		{ID: "s1", WorkflowID: "wf", Kind: ScheduleKindInterval, IntervalSeconds: 30, OverlapPolicy: "allow"},
	}
	for i, rec := range bad {
		if _, err := s.PutSchedule(ctx, rec); !errors.Is(err, ErrInvalid) {
			t.Fatalf("case %d: expected ErrInvalid, got %v", i, err)
		}
	}

	next := now.Add(time.Minute)
	saved, err := s.PutSchedule(ctx, ScheduleRecord{
		ID: "sc-1", WorkflowID: "wf-1", Name: "Poll", Kind: ScheduleKindInterval, IntervalSeconds: 60,
		Enabled: true, PollCursor: "42:10", NextRunAt: &next, CreatedBy: "op-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if saved.Timezone != "UTC" || saved.MissedPolicy != MissedSkip || saved.OverlapPolicy != ScheduleOverlapSkip {
		t.Fatalf("expected defaults applied, got %+v", saved)
	}

	// Updating without pollCursor preserves existing pollCursor and createdBy.
	upd, err := s.PutSchedule(ctx, ScheduleRecord{
		ID: "sc-1", WorkflowID: "wf-1", Name: "Poll Renamed", Kind: ScheduleKindInterval, IntervalSeconds: 120,
		Enabled: true, NextRunAt: &next,
	})
	if err != nil || upd.PollCursor != "42:10" || upd.CreatedBy != "op-1" || upd.Name != "Poll Renamed" {
		t.Fatalf("expected preserved cursor/createdBy on update, got %+v err=%v", upd, err)
	}

	// UpdateScheduleState updates cursor & status independently.
	if err := s.UpdateScheduleState(ctx, "sc-1", ScheduleStatePatch{
		SetCursor: true, PollCursor: "42:25", LastRunAt: &now, LastStatus: DeliveryCompleted,
	}); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetSchedule(ctx, "sc-1")
	if err != nil || got.PollCursor != "42:25" || got.LastStatus != DeliveryCompleted {
		t.Fatalf("unexpected state after patch: %+v err=%v", got, err)
	}

	// RecordScheduleDelivery deduplicates on (schedule_id, scheduled_for).
	fresh1, err := s.RecordScheduleDelivery(ctx, ScheduleDelivery{ID: "d1", ScheduleID: "sc-1", ScheduledFor: now, Status: DeliveryTriggered, CursorBefore: "42:10"})
	if err != nil || !fresh1 {
		t.Fatalf("expected first delivery fresh, got %v err=%v", fresh1, err)
	}
	fresh2, err := s.RecordScheduleDelivery(ctx, ScheduleDelivery{ID: "d2", ScheduleID: "sc-1", ScheduledFor: now, Status: DeliveryTriggered})
	if err != nil || fresh2 {
		t.Fatalf("expected duplicate slot rejected, got %v err=%v", fresh2, err)
	}
	if err := s.UpdateScheduleDelivery(ctx, "d1", "run-1", DeliveryFailed, "boom", "42:25"); err != nil {
		t.Fatal(err)
	}
	dels, err := s.ListScheduleDeliveries(ctx, "sc-1", 10)
	if err != nil || len(dels) != 1 || dels[0].Status != DeliveryFailed || dels[0].CursorAfter != "42:25" {
		t.Fatalf("unexpected deliveries: %+v err=%v", dels, err)
	}

	// DeleteSchedule cascades delivery deletion.
	if err := s.DeleteSchedule(ctx, "sc-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetSchedule(ctx, "sc-1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound after delete, got %v", err)
	}
	if rem, _ := s.ListScheduleDeliveries(ctx, "sc-1", 10); len(rem) != 0 {
		t.Fatalf("expected deliveries cascaded on delete, got %+v", rem)
	}
}

