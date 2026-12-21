package executor

import (
	"errors"
	"testing"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func TestGmailSendRequiresReviewedMessageContents(t *testing.T) {
	_, err := parseGmailParams(map[string]any{
		"connectorId": "mail", "draftId": "draft-1", "to": []any{"reviewed@example.test"},
	}, "gmail.send")
	if !errors.Is(err, ErrNotApplied) {
		t.Fatalf("a draft reference alone cannot bind the content being reviewed: %v", err)
	}
}

func TestNamedConnectorActionRetainsGovernanceWithAgentMetadata(t *testing.T) {
	e := newLifecycleExecutor(store.NewMemoryStore(), nil)
	task := core.NewTask("send", "workflow", "gmail.send", "", map[string]any{
		"connectorId": "reviewed-mail", "to": []any{"reviewed@example.test"}, "body": "review",
	}, nil)
	task.AgentID = "assigned-agent"
	wf := testWorkflow(t, "workflow", task)
	got, err := e.describeAction(t.Context(), nil, wf, task, nil, nil)
	if err != nil || !got.Governed || got.Operation != "gmail.send" {
		t.Fatalf("connector action lost its governance: %+v %v", got, err)
	}
}

func TestWorkflowKnowledgeSearchUsesAdmittedMember(t *testing.T) {
	ctx := t.Context()
	db := store.NewMemoryStore()
	for _, id := range []string{"alice", "bob"} {
		if err := db.CreateMember(ctx, store.Member{ID: id, Kind: "user", Role: "operator", KeyDigest: id}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.PutKnowledgeDocument(ctx, store.KnowledgeDocument{
		SourceType: "file", SourceID: "file-1", Revision: "v1", Title: "Runbook",
		AllowedMembers: []string{"alice"}, Status: store.KnowledgeStatusActive,
	}, []store.KnowledgeChunk{{Text: "quarterly runbook", Location: "p1"}}); err != nil {
		t.Fatal(err)
	}
	e := newLifecycleExecutor(db, nil)
	w := knowledgeWorker{executor: e, operation: "knowledge.search"}
	task := core.NewTask("lookup", "workflow", "knowledge.search", "", map[string]any{"query": "quarterly runbook"}, nil)
	for _, tc := range []struct {
		actor    string
		evidence bool
	}{{"alice", true}, {"bob", false}, {"", false}} {
		out, err := w.Execute(ctx, &ExecutionContext{requestedBy: tc.actor}, task)
		if err != nil || out["evidence"] != tc.evidence {
			t.Fatalf("actor %q evidence = %v, want %v, err = %v", tc.actor, out["evidence"], tc.evidence, err)
		}
	}
}
