package observer

import (
	"context"
	"log/slog"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

// AuditLogger records all system events as structured log lines.
// In a future iteration this can persist to a dedicated audit table in the store.
type AuditLogger struct {
	store store.Store
}

func NewAuditLogger(s store.Store) *AuditLogger {
	return &AuditLogger{store: s}
}

func (l *AuditLogger) Handle(event events.Event) {
	event.Payload = RedactPayload(event.Payload)
	record := store.EventToRecord(event)
	record.Message = RedactString(record.Message)
	if event.RunID == "" {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := l.store.SaveEvent(ctx, record); err != nil {
			slog.Error("audit persist failed",
				"workspace_id", l.store.WorkspaceID(),
				"event_type", string(event.Type),
				"workflow_id", event.WorkflowID,
				"task_id", event.TaskID,
				"error", RedactString(err.Error()),
			)
		}
	}

	attrs := []any{
		"workspace_id", l.store.WorkspaceID(),
		"event_type", string(event.Type),
		"workflow_id", event.WorkflowID,
		"run_id", event.RunID,
		"task_id", event.TaskID,
		"severity", record.Severity,
		"message", record.Message,
		"timestamp", event.Timestamp.Format("2006-01-02T15:04:05Z07:00"),
	}
	for _, field := range []string{"actor", "provider", "model", "attempt", "actionKey", "idempotencyKey"} {
		if val, ok := event.Payload[field]; ok && val != "" {
			attrs = append(attrs, field, val)
		}
	}
	attrs = append(attrs, "payload", event.Payload)
	slog.Info("audit", attrs...)
}
