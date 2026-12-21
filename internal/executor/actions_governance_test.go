package executor

import (
	"strings"
	"testing"

	"github.com/AniruthKarthik/llm-orchestrator/internal/agents"
	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func TestDescribeActionGovernanceAndSecretRedactionAcrossAllConnectors(t *testing.T) {
	const secret = "super-sensitive-bearer-value-987654"
	cases := []struct {
		name     string
		taskName string
		input    map[string]any
		wantCat  string
		wantDest string
		mutInput map[string]any
	}{
		{
			name: "sheets.update", taskName: "sheets.update",
			input:    map[string]any{"connectorId": "c1", "spreadsheetId": "sheet-1", "range": "A1:B2", "values": []any{[]any{"ok", "Bearer " + secret}}},
			mutInput: map[string]any{"connectorId": "c1", "spreadsheetId": "sheet-1", "range": "A1:B2", "values": []any{[]any{"CHANGED", "Bearer " + secret}}},
			wantCat:  "record", wantDest: "sheets:sheet-1/A1:B2",
		},
		{
			name: "drive.mkdir", taskName: "drive.mkdir",
			input:    map[string]any{"connectorId": "c1", "name": "Reports"},
			mutInput: map[string]any{"connectorId": "c1", "name": "Reports2"},
			wantCat:  "file", wantDest: "drive:Reports",
		},
		{
			name: "gmail.send", taskName: "gmail.send",
			input:    map[string]any{"connectorId": "c1", "to": "alice@example.test", "subject": "Hi", "body": "Bearer " + secret},
			mutInput: map[string]any{"connectorId": "c1", "to": "eve@example.test", "subject": "Hi", "body": "Bearer " + secret},
			wantCat:  "message", wantDest: "gmail:alice@example.test",
		},
		{
			name: "docs.edit", taskName: "docs.edit",
			input:    map[string]any{"connectorId": "c1", "documentId": "doc-1", "requiredRevisionId": "r1", "insertText": "hello"},
			mutInput: map[string]any{"connectorId": "c1", "documentId": "doc-1", "requiredRevisionId": "r2", "insertText": "hello"},
			wantCat:  "file", wantDest: "docs:doc-1",
		},
		{
			name: "calendar.create", taskName: "calendar.create",
			input:    map[string]any{"connectorId": "c1", "calendarId": "primary", "summary": "Sync", "start": "2026-12-22T10:00:00Z", "end": "2026-12-22T11:00:00Z", "timeZone": "UTC", "attendees": []any{"a@example.test"}},
			mutInput: map[string]any{"connectorId": "c1", "calendarId": "primary", "summary": "Sync", "start": "2026-12-22T10:00:00Z", "end": "2026-12-22T11:00:00Z", "timeZone": "America/New_York", "attendees": []any{"a@example.test"}},
			wantCat:  "record", wantDest: "calendar:primary",
		},
		{
			name: "slack.post", taskName: "slack.post",
			input:    map[string]any{"connectorId": "c1", "channel": "C-OPS", "text": "Bearer " + secret},
			mutInput: map[string]any{"connectorId": "c1", "channel": "C-OTHER", "text": "Bearer " + secret},
			wantCat:  "message", wantDest: "slack:C-OPS",
		},
		{
			name: "discord.post", taskName: "discord.post",
			input:    map[string]any{"connectorId": "c1", "guildId": "G-1", "channelId": "C-1", "content": "Bearer " + secret},
			mutInput: map[string]any{"connectorId": "c1", "guildId": "G-1", "channelId": "C-2", "content": "Bearer " + secret},
			wantCat:  "message", wantDest: "discord:G-1/C-1",
		},
		{
			name: "whatsapp.send_text", taskName: "whatsapp.send_text",
			input:    map[string]any{"connectorId": "c1", "phoneNumberId": "1001", "to": "+15551234567", "body": "Bearer " + secret},
			mutInput: map[string]any{"connectorId": "c1", "phoneNumberId": "1001", "to": "+15559999999", "body": "Bearer " + secret},
			wantCat:  "message", wantDest: "whatsapp:1001/15551234567",
		},
		{
			name: "whatsapp.send_template", taskName: "whatsapp.send_template",
			input:    map[string]any{"connectorId": "c1", "phoneNumberId": "1001", "to": "+15551234567", "templateName": "alert_ok", "bodyParams": []any{"v1"}},
			mutInput: map[string]any{"connectorId": "c1", "phoneNumberId": "1001", "to": "+15551234567", "templateName": "alert_ok", "bodyParams": []any{"v2"}},
			wantCat:  "message", wantDest: "whatsapp:1001/15551234567",
		},
		{
			name: "smtp.send", taskName: "smtp.send",
			input:    map[string]any{"connectorId": "c1", "host": "smtp.example.test", "from": "ops@example.test", "to": "a@example.test", "subject": "Hi", "body": "Bearer " + secret},
			mutInput: map[string]any{"connectorId": "c1", "host": "smtp.example.test", "from": "ops@example.test", "to": "b@example.test", "subject": "Hi", "body": "Bearer " + secret},
			wantCat:  "message", wantDest: "smtp:a@example.test",
		},
		{
			name: "memory.write", taskName: "memory.write",
			input:    map[string]any{"scope": "workspace", "kind": "research", "key": "k1", "data": map[string]any{"note": "Bearer " + secret, "api_key": secret}},
			mutInput: map[string]any{"scope": "workspace", "kind": "research", "key": "k1", "data": map[string]any{"note": "other"}},
			wantCat:  "record", wantDest: "memory:workspace/research/k1",
		},
		{
			name: "memory.delete", taskName: "memory.delete",
			input:    map[string]any{"id": "mem-1"},
			mutInput: map[string]any{"id": "mem-2"},
			wantCat:  "record", wantDest: "memory:id/mem-1",
		},
	}

	exec := NewExecutor(NewWorkerRegistry(), agents.NewAgentRegistry(), core.NewMemoryRegistry(), core.NewToolRegistry(), core.NewToolPolicy(), events.NewEventBus(8), store.NewMemoryStore())
	ctx := t.Context()
	wf := testWorkflow(t, "wf", core.NewTask("t1", "wf", "noop", "", nil, nil))

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t1 := core.NewTask("t1", "wf", tc.taskName, "", tc.input, nil)
			d1, err := exec.describeAction(ctx, nil, wf, t1, t1.Input, nil)
			if err != nil {
				t.Fatalf("describeAction failed: %v", err)
			}
			if !d1.Governed || d1.Category != tc.wantCat || d1.Destination != tc.wantDest {
				t.Fatalf("unexpected descriptor: %+v", d1)
			}
			if strings.Contains(d1.Preview, secret) {
				t.Fatalf("secret leaked in approval preview for %s: %s", tc.name, d1.Preview)
			}
			t2 := core.NewTask("t1", "wf", tc.taskName, "", tc.mutInput, nil)
			d2, err := exec.describeAction(ctx, nil, wf, t2, t2.Input, nil)
			if err != nil {
				t.Fatalf("describeAction(mut) failed: %v", err)
			}
			if d1.ParamDigest == d2.ParamDigest {
				t.Fatalf("expected ParamDigest to change when sensitive field mutated for %s", tc.name)
			}
		})
	}

	// calendar.create with proposeOnly=true must NOT trigger governed side effect.
	prop := core.NewTask("p", "wf", "calendar.create", "", map[string]any{
		"connectorId": "c1", "calendarId": "primary", "summary": "Idea",
		"start": "2026-12-22T10:00:00Z", "end": "2026-12-22T11:00:00Z", "timeZone": "UTC", "proposeOnly": true,
	}, nil)
	dp, err := exec.describeAction(ctx, nil, wf, prop, prop.Input, nil)
	if err != nil || dp.Governed {
		t.Fatalf("proposeOnly calendar.create should not be governed: %+v err=%v", dp, err)
	}
}
