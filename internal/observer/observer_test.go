package observer

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestRedactPayloadPreservesTokenMetrics(t *testing.T) {
	payload := map[string]any{
		"prompt_tokens":     120,
		"completion_tokens": 45,
		"total_tokens":      165,
		"api_key":           "sk-live-1234567890abcdef",
		"authorization":     "Bearer my-secret-jwt",
		"note":              "used sk-abcdefghijklmnopqrstuvwxyz and Bearer tok123",
		"nested": map[string]any{
			"password": "pw",
			"safe":     "ok",
		},
	}
	out := RedactPayload(payload)
	if out["prompt_tokens"] != 120 || out["completion_tokens"] != 45 || out["total_tokens"] != 165 {
		t.Fatalf("token metrics were redacted: %+v", out)
	}
	if out["api_key"] != "[REDACTED]" || out["authorization"] != "[REDACTED]" {
		t.Fatalf("sensitive keys not redacted: %+v", out)
	}
	note, _ := out["note"].(string)
	if strings.Contains(note, "sk-abcdef") || strings.Contains(note, "tok123") {
		t.Fatalf("inline secret not redacted: %s", note)
	}
	nested := out["nested"].(map[string]any)
	if nested["password"] != "[REDACTED]" || nested["safe"] != "ok" {
		t.Fatalf("nested redaction failed: %+v", nested)
	}
}

func TestAlertTrackerAndSpanRecorder(t *testing.T) {
	now := time.Now().UTC()
	tracker := NewAlertTracker(time.Minute, 3)
	tracker.RecordRateLimit(now.Add(-2 * time.Minute)) // expired outside window
	tracker.RecordRateLimit(now.Add(-10 * time.Second))
	tracker.RecordRateLimit(now.Add(-5 * time.Second))
	if got := tracker.Snapshot(now, 0, 0, 0); len(got) != 0 {
		t.Fatalf("unexpected alert before threshold: %+v", got)
	}
	tracker.RecordRateLimit(now)
	tracker.RecordStuckRun("wf-1", "run-1", now)
	tracker.RecordBudgetExhausted("token limit exceeded with Bearer abc123", now)
	alerts := tracker.Snapshot(now, 5, 2, 4)
	if len(alerts) != 6 {
		t.Fatalf("expected 6 active alerts, got %+v", alerts)
	}
	for _, a := range alerts {
		if strings.Contains(a.Message, "abc123") {
			t.Fatalf("alert leaked bearer secret: %+v", a)
		}
	}

	recorder := NewSpanRecorder(2)
	ctx, parent := recorder.StartSpan(context.Background(), "run")
	parent.Attributes["run_id"] = "run-1"
	parent.Attributes["api_key"] = "sk-secret"
	_, child := recorder.StartSpan(ctx, "task")
	child.Attributes["run_id"] = "run-1"
	child.Attributes["actor"] = "alice"
	recorder.EndSpan(child)
	recorder.EndSpan(parent)
	spans := recorder.ListByRun("run-1")
	if len(spans) != 2 || spans[0].ParentID != parent.SpanID || spans[1].Attributes["api_key"] != "[REDACTED]" {
		t.Fatalf("unexpected spans: %+v", spans)
	}
}

