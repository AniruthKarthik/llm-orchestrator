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

