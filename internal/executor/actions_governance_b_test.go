package executor

import (
	"strings"
	"testing"

	"github.com/AniruthKarthik/llm-orchestrator/internal/agents"
	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func TestDescribeActionGovernanceK04ThroughB03AndRedaction(t *testing.T) {
	const secret = "top-secret-b-phase-token-112233"
	exec := NewExecutor(NewWorkerRegistry(), agents.NewAgentRegistry(), core.NewMemoryRegistry(), core.NewToolRegistry(), core.NewToolPolicy(), events.NewEventBus(8), store.NewMemoryStore())
	ctx := t.Context()
	wf := testWorkflow(t, "wf-b", core.NewTask("t1", "wf-b", "noop", "", nil, nil))

	cases := []struct {
		name     string
		taskName string
		input    map[string]any
		mutInput map[string]any
		wantCat  string
		wantDest string
	}{
		{
			name: "knowledge.index", taskName: "knowledge.index",
			input:    map[string]any{"sourceType": "docs", "sourceId": "d-1", "title": "Spec Bearer " + secret, "revision": "r1", "text": "hello"},
			mutInput: map[string]any{"sourceType": "docs", "sourceId": "d-1", "title": "Spec", "revision": "r2", "text": "hello"},
			wantCat:  "record", wantDest: "knowledge:docs/d-1",
		},
		{
			name: "knowledge.status", taskName: "knowledge.status",
			input:    map[string]any{"documentId": "doc-9", "status": "REVOKED"},
			mutInput: map[string]any{"documentId": "doc-9", "status": "STALE"},
			wantCat:  "record", wantDest: "knowledge:doc/doc-9",
		},
		{
			name: "research.collect", taskName: "research.collect",
			input:    map[string]any{"allowedHosts": []any{"api.example.test"}, "sources": []any{"https://api.example.test/leads"}, "dataUse": "lead_research", "storeInMemory": true},
			mutInput: map[string]any{"allowedHosts": []any{"api.example.test"}, "sources": []any{"https://api.example.test/other"}, "dataUse": "lead_research", "storeInMemory": true},
			wantCat:  "record", wantDest: "research:api.example.test",
		},
		{
			name: "crm.upsert", taskName: "crm.upsert",
			input:    map[string]any{"connectorId": "crm-1", "baseUrl": "https://crm.example.test", "email": "ada@acme.test", "expectedEtag": "v1", "fields": map[string]any{"note": "Bearer " + secret, "api_key": secret}},
			mutInput: map[string]any{"connectorId": "crm-1", "baseUrl": "https://crm.example.test", "email": "ada@acme.test", "expectedEtag": "v2", "fields": map[string]any{"note": "ok"}},
			wantCat:  "record", wantDest: "crm:contact/ada@acme.test",
		},
		{
			name: "social.publish", taskName: "social.publish",
			input:    map[string]any{"connectorId": "soc-1", "baseUrl": "http://127.0.0.1:8080", "platform": "x", "surface": "post", "text": "Launch Bearer " + secret},
			mutInput: map[string]any{"connectorId": "soc-1", "baseUrl": "http://127.0.0.1:8080", "platform": "x", "surface": "post", "text": "Different post"},
			wantCat:  "message", wantDest: "social:x/post",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t1 := core.NewTask("t1", "wf-b", tc.taskName, "", tc.input, nil)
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
			t2 := core.NewTask("t1", "wf-b", tc.taskName, "", tc.mutInput, nil)
			d2, err := exec.describeAction(ctx, nil, wf, t2, t2.Input, nil)
			if err != nil {
				t.Fatalf("describeAction(mut) failed: %v", err)
			}
			if d1.ParamDigest == d2.ParamDigest {
				t.Fatalf("expected ParamDigest change on mutation for %s", tc.name)
			}
		})
	}
}
