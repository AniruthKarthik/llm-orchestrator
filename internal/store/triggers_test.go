package store

import (
	"errors"
	"testing"
	"time"
)

func TestEventTriggerStoreCRUDStateDedupAndValidation(t *testing.T) {
	ctx := t.Context()
	s := NewMemoryStore()

	// Reject invalid source, raw sk- secret, bad skew, missing workflowId.
	for i, tr := range []EventTrigger{
		{ID: "", Source: "webhook", WorkflowID: "wf", SecretRef: "sec"},
		{ID: "t1", Source: "fax", WorkflowID: "wf", SecretRef: "sec"},
		{ID: "t1", Source: "webhook", WorkflowID: "", SecretRef: "sec"},
		{ID: "t1", Source: "webhook", WorkflowID: "wf", SecretRef: "sk-leaked-raw-key"},
		{ID: "t1", Source: "webhook", WorkflowID: "wf", SecretRef: "sec", MaxSkewSeconds: 9999},
	} {
		if _, err := s.PutEventTrigger(ctx, tr); !errors.Is(err, ErrInvalid) {
			t.Fatalf("case %d: expected ErrInvalid, got %v", i, err)
		}
	}

	exp := time.Now().UTC().Add(24 * time.Hour).Truncate(time.Second)
	saved, err := s.PutEventTrigger(ctx, EventTrigger{
		ID: "tr-1", Name: "Drive", Source: "drive", WorkflowID: "wf-1",
		SecretRef: "sec-drv", Enabled: true, Cursor: "p-1", SubscriptionID: "sub-1",
		SubscriptionExpiresAt: &exp, CreatedBy: "op-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if saved.MaxSkewSeconds != 300 {
		t.Fatalf("expected default maxSkewSeconds=300, got %+v", saved)
	}

	// Updating config preserves cursor, subscriptionId, expiry, and createdBy.
	upd, err := s.PutEventTrigger(ctx, EventTrigger{
		ID: "tr-1", Name: "Drive Updated", Source: "drive", WorkflowID: "wf-2",
		SecretRef: "sec-drv", Enabled: true,
	})
	if err != nil || upd.Cursor != "p-1" || upd.SubscriptionID != "sub-1" || upd.SubscriptionExpiresAt == nil || upd.CreatedBy != "op-1" {
		t.Fatalf("expected cursor/subscription preserved on update, got %+v err=%v", upd, err)
	}

	newExp := exp.Add(48 * time.Hour)
	if err := s.UpdateTriggerCursorAndSubscription(ctx, "tr-1", "p-2", "sub-2", &newExp); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetEventTrigger(ctx, "tr-1")
	if err != nil || got.Cursor != "p-2" || got.SubscriptionID != "sub-2" || !got.SubscriptionExpiresAt.Equal(newExp) {
		t.Fatalf("unexpected state after renewal: %+v err=%v", got, err)
	}

	// Delivery dedup & status filtering.
	ok1, err := s.RecordTriggerDelivery(ctx, TriggerDelivery{ID: "td1", TriggerID: "tr-1", Source: "drive", DeliveryID: "ev-1", Status: TriggerStatusDispatched})
	if err != nil || !ok1 {
		t.Fatalf("expected fresh delivery, got %v err=%v", ok1, err)
	}
	ok2, err := s.RecordTriggerDelivery(ctx, TriggerDelivery{ID: "td2", TriggerID: "tr-1", Source: "drive", DeliveryID: "ev-1", Status: TriggerStatusDispatched})
	if err != nil || ok2 {
		t.Fatalf("expected duplicate delivery rejected, got %v err=%v", ok2, err)
	}
	_, _ = s.RecordTriggerDelivery(ctx, TriggerDelivery{ID: "td3", TriggerID: "tr-1", Source: "drive", DeliveryID: "ev-2", Status: TriggerStatusRejected, Error: "bad sig"})
	_ = s.UpdateTriggerDelivery(ctx, "td1", "run-1", TriggerStatusFailed, "timeout")

	failed, err := s.ListTriggerDeliveries(ctx, "tr-1", TriggerStatusFailed, 10)
	if err != nil || len(failed) != 1 || failed[0].ID != "td1" {
		t.Fatalf("expected 1 FAILED delivery, got %+v err=%v", failed, err)
	}
	rejected, err := s.ListTriggerDeliveries(ctx, "tr-1", TriggerStatusRejected, 10)
	if err != nil || len(rejected) != 1 || rejected[0].ID != "td3" {
		t.Fatalf("expected 1 REJECTED delivery, got %+v err=%v", rejected, err)
	}

	// Delete cascades trigger deliveries.
	if err := s.DeleteEventTrigger(ctx, "tr-1"); err != nil {
		t.Fatal(err)
	}
	if rem, _ := s.ListTriggerDeliveries(ctx, "tr-1", "", 10); len(rem) != 0 {
		t.Fatalf("expected deliveries cascaded on delete, got %+v", rem)
	}
}

func TestEventTriggerAdmissionAtomic(t *testing.T) {
	t.Run("memory", func(t *testing.T) { checkEventTriggerAdmission(t, NewMemoryStore()) })
	t.Run("postgres", func(t *testing.T) {
		db, err := NewPostgresStore(t.Context(), postgresTestSchema(t), postgresTestMigrations)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		checkEventTriggerAdmission(t, db)
	})
}

func checkEventTriggerAdmission(t *testing.T, db Store) {
	t.Helper()
	ctx := t.Context()
	now := time.Now().UTC()
	if err := db.CreateMember(ctx, Member{ID: "operator", Kind: "service", Role: "operator", KeyDigest: "fixture"}); err != nil {
		t.Fatal(err)
	}
	trigger, err := db.PutEventTrigger(ctx, EventTrigger{
		ID: "hook", Source: "webhook", WorkflowID: "workflow", SecretRef: "secret-ref",
		Enabled: true, Cursor: "old", CreatedBy: "operator",
		ExecutionIdentity: AdmissionIdentity{MemberID: "operator", KeyDigest: "fixture"},
	})
	if err != nil {
		t.Fatal(err)
	}
	prepare := func(id string) (RunRecord, TaskRecord) {
		wf := WorkflowRecord{ID: trigger.WorkflowID, Name: "Workflow", Status: "PENDING", CreatedAt: now}
		task := TaskRecord{ID: "task", WorkflowID: wf.ID, Name: "Task", Status: "PENDING", RunID: id, CreatedAt: now}
		run := RunRecord{ID: id, WorkflowID: wf.ID, Status: RunQueued, CreatedAt: now,
			Definition: Definition{Workflow: wf, Tasks: []TaskRecord{task}, RequestedBy: "operator"},
			Admission: RunAdmission{Trigger: &TriggerAdmission{TriggerUpdatedAt: trigger.UpdatedAt,
				Delivery: TriggerDelivery{ID: "td-" + id, TriggerID: trigger.ID, Source: trigger.Source, DeliveryID: "same-delivery"},
				Cursor:   "next",
			}},
		}
		return run, task
	}
	run1, task1 := prepare("run-1")
	run2, task2 := prepare("run-2")
	if err := db.SetMemberRole(ctx, "operator", "reader"); err != nil {
		t.Fatal(err)
	}
	if err := db.CreateRun(ctx, run1, []TaskRecord{task1}, nil); !errors.Is(err, ErrAdmissionActor) {
		t.Fatalf("revoked actor error = %v", err)
	}
	if _, err := db.GetRun(ctx, run1.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revoked actor left a run: %v", err)
	}
	if _, err := db.GetTriggerDelivery(ctx, trigger.ID, "same-delivery"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revoked actor left a delivery: %v", err)
	}
	if err := db.SetMemberRole(ctx, "operator", "operator"); err != nil {
		t.Fatal(err)
	}

	type result struct {
		id  string
		err error
	}
	results := make(chan result, 2)
	go func() { results <- result{run1.ID, db.CreateRun(ctx, run1, []TaskRecord{task1}, nil)} }()
	go func() { results <- result{run2.ID, db.CreateRun(ctx, run2, []TaskRecord{task2}, nil)} }()
	accepted := ""
	for range 2 {
		r := <-results
		if errors.Is(r.err, ErrConflict) {
			if _, err := db.GetRun(ctx, r.id); !errors.Is(err, ErrNotFound) {
				t.Fatalf("rejected admission left a run: %v", err)
			}
		} else if r.err != nil || accepted != "" {
			t.Fatalf("unexpected delivery outcome: %+v; already accepted %s", r, accepted)
		} else {
			accepted = r.id
		}
	}
	d, err := db.GetTriggerDelivery(ctx, trigger.ID, "same-delivery")
	if accepted == "" || err != nil || d.RunID != accepted {
		t.Fatalf("delivery = %+v, err = %v; accepted %q", d, err, accepted)
	}
	state, err := db.GetEventTrigger(ctx, trigger.ID)
	if err != nil || state.Cursor != "next" {
		t.Fatalf("cursor = %q, err = %v", state.Cursor, err)
	}
	if err := db.DeleteMember(ctx, "operator"); err != nil {
		t.Fatal(err)
	}
	if err := db.CreateMember(ctx, Member{ID: "operator", Kind: "service", Role: "operator", KeyDigest: "new-fixture"}); err != nil {
		t.Fatal(err)
	}
	trigger = state
	run, task := prepare("replacement-member")
	run.Admission.Trigger.Delivery.DeliveryID = "next-delivery"
	if err := db.CreateRun(ctx, run, []TaskRecord{task}, nil); !errors.Is(err, ErrAdmissionActor) {
		t.Fatalf("replacement member inherited an enrollment: %v", err)
	}
}
