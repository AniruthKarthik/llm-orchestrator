package executor

import (
	"strings"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/agents"
	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func TestKnowledgeWorkersIndexSheetsFileRedactAndSearch(t *testing.T) {
	ctx := t.Context()
	s := store.NewMemoryStore()
	exec := NewExecutor(NewWorkerRegistry(), agents.NewAgentRegistry(), core.NewMemoryRegistry(), core.NewToolRegistry(), core.NewToolPolicy(), events.NewEventBus(32), s)

	// Index Sheets rows with secret redaction.
	idxSheets := core.NewTask("i1", "wf-k-1", "knowledge.index", "", map[string]any{
		"sourceType": "sheets", "sourceId": "sheet-42", "title": "Q4 Targets", "revision": "r7",
		"sheetName": "Targets",
		"rows":      []any{map[string]any{"region": "EMEA", "target": 500000, "token": "raw-secret"}},
	}, nil)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-k-1", idxSheets)); err != nil {
		t.Fatalf("knowledge.index sheets failed: %v", err)
	}

	// Index F05 FileHandle directly.
	saved, err := s.PutFile(ctx, store.FileRecord{
		Handle: core.FileHandle{WorkspaceID: s.WorkspaceID(), ID: "file-doc-1"},
		Name:   "onboarding.txt", MediaType: "text/plain", CreatedBy: "builder",
		ExpiresAt: time.Now().UTC().Add(time.Hour),
		Data:      []byte("New engineers complete security review and laptop provisioning on day one."),
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	idxFile := core.NewTask("i2", "wf-k-2", "knowledge.index", "", map[string]any{
		"sourceType": "file", "sourceId": saved.Handle.ID, "title": "Onboarding", "revision": "v1",
		"fileHandle": map[string]any{"workspaceId": saved.Handle.WorkspaceID, "id": saved.Handle.ID, "version": saved.Handle.Version},
	}, nil)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-k-2", idxFile)); err != nil {
		t.Fatalf("knowledge.index file failed: %v", err)
	}

	// Search returns redacted Sheets hit with row location and revision citation.
	sr := core.NewTask("s1", "wf-k-3", "knowledge.search", "", map[string]any{
		"query": "EMEA target", "memberId": "u1", "role": "reader",
	}, nil)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-k-3", sr)); err != nil {
		t.Fatal(err)
	}
	hits := sr.Output["hits"].([]store.KnowledgeHit)
	if sr.Output["evidence"] != true || len(hits) != 1 || !strings.Contains(hits[0].Location, "Targets!R1-R1") || strings.Contains(hits[0].Snippet, "raw-secret") {
		t.Fatalf("unexpected sheets search result: %#v", sr.Output)
	}

	// No-evidence outcome.
	srNone := core.NewTask("s2", "wf-k-4", "knowledge.search", "", map[string]any{
		"query": "submarine navigation", "memberId": "u1", "role": "reader",
	}, nil)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-k-4", srNone)); err != nil {
		t.Fatal(err)
	}
	if srNone.Output["evidence"] != false || srNone.Output["message"] == "" {
		t.Fatalf("expected explicit no-evidence outcome, got %#v", srNone.Output)
	}

	// Status transition to REVOKED removes doc from search immediately.
	doc := idxFile.Output["document"].(store.KnowledgeDocument)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-k-5", core.NewTask("st", "wf-k-5", "knowledge.status", "", map[string]any{
		"documentId": doc.ID, "status": "REVOKED",
	}, nil))); err != nil {
		t.Fatal(err)
	}
	srRev := core.NewTask("s3", "wf-k-6", "knowledge.search", "", map[string]any{
		"query": "laptop provisioning", "memberId": "owner", "role": "owner",
	}, nil)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-k-6", srRev)); err != nil {
		t.Fatal(err)
	}
	if srRev.Output["evidence"] != false {
		t.Fatalf("revoked knowledge doc still returned: %#v", srRev.Output)
	}
}

