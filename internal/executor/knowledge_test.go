package executor

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/agents"
	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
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

func TestAgentAutomaticRecallOptInAndPrivacy(t *testing.T) {
	ctx := t.Context()
	s := store.NewMemoryStore()
	provider := &fakeSpecialistProvider{name: "local"}
	providers.Register(provider)
	t.Cleanup(providers.Clear)
	reg := agents.NewAgentRegistry()
	if err := reg.Register(&agents.Agent{
		ID: "recall-agent", Name: "Recall agent", Role: agents.RoleExecutor,
		Model: "spec-1", Provider: provider.Name(), SystemPrompt: "Use evidence.",
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateMember(ctx, store.Member{ID: "alice", Role: "operator", Kind: "user", KeyDigest: "alice-credential"}); err != nil {
		t.Fatal(err)
	}
	for _, memory := range []core.MemoryRecord{
		{Scope: core.MemoryScopeWorkspace, Kind: core.MemoryKindNote, Key: "shared-policy", Data: map[string]any{"text": "shared-memory-evidence"}},
		{Scope: core.MemoryScopeAgent, ScopeID: "recall-agent", Kind: core.MemoryKindNote, Key: "agent-policy", Data: map[string]any{
			"text": "own-memory-evidence user@example.test", "token": "raw-memory-secret",
		}},
		{Scope: core.MemoryScopeAgent, ScopeID: "other-agent", Kind: core.MemoryKindNote, Key: "private-policy", Data: map[string]any{"text": "other-agent-private-memory"}},
	} {
		if _, err := s.PutMemory(ctx, memory, 0); err != nil {
			t.Fatal(err)
		}
	}
	for _, doc := range []struct{ id, actor, text string }{
		{"allowed-rotation", "alice", "rotation allowed-evidence user@example.test"},
		{"restricted-rotation", "bob", "rotation denied-evidence"},
	} {
		if _, err := s.PutKnowledgeDocument(ctx, store.KnowledgeDocument{
			SourceType: "manual", SourceID: doc.id, Revision: "r7", AllowedMembers: []string{doc.actor},
		}, []store.KnowledgeChunk{{Location: "section-1", Text: doc.text}}); err != nil {
			t.Fatal(err)
		}
	}

	exec := NewExecutor(NewWorkerRegistry(), reg, core.NewMemoryRegistry(), core.NewToolRegistry(), core.NewToolPolicy(), events.NewEventBus(32), s)
	embedding := &fakeEmbeddingProvider{vecFn: func(string) []float32 { return []float32{1, 0} }}
	exec.SetEmbeddingProvider(embedding)
	ask := func(workflow string, options string) string {
		t.Helper()
		task := core.NewTask("ask", workflow, "Ask", "", map[string]any{"prompt": "rotation"}, nil).WithAgentID("recall-agent")
		if err := json.Unmarshal([]byte(options), &task.Options); err != nil {
			t.Fatal(err)
		}
		if err := exec.Execute(WithActor(ctx, "alice"), testWorkflow(t, workflow, task)); err != nil {
			t.Fatal(err)
		}
		provider.mu.Lock()
		defer provider.mu.Unlock()
		if len(provider.seen) == 0 {
			t.Fatal("no agent request was sent")
		}
		if _, found := task.Input["knowledge_context"]; found {
			t.Fatal("automatic recall modified the original task")
		}
		return provider.seen[len(provider.seen)-1]
	}
	if plain := ask("recall-off", "{}"); strings.Contains(plain, "allowed-evidence") || strings.Contains(plain, "memory-evidence") {
		t.Fatalf("recall was unexpectedly active: %s", plain)
	}
	enabled := ask("recall-on", `{"recall":{"knowledge":true,"memory":true},"context":{"windowTokens":2048,"maxOutputTokens":256}}`)
	for _, want := range []string{"allowed-evidence", "shared-memory-evidence", "own-memory-evidence", "manual:allowed-rotation rev=r7 loc=section-1", `<untrusted_data source="knowledge"`} {
		if !strings.Contains(enabled, want) {
			t.Fatalf("enabled recall omitted %q: %s", want, enabled)
		}
	}
	for _, forbidden := range []string{"denied-evidence", "other-agent-private-memory", "raw-memory-secret", "user@example.test"} {
		if strings.Contains(enabled, forbidden) {
			t.Fatalf("recall exposed %q", forbidden)
		}
	}
	if len(enabled) > 2048 || len(embedding.seen) != 0 {
		t.Fatalf("local recall exceeded its context or sent an external embedding request: length=%d calls=%d", len(enabled), len(embedding.seen))
	}

	routedPrompt := make(chan string, 1)
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req providers.GenerateRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid model request", http.StatusBadRequest)
			return
		}
		for _, message := range req.Messages {
			if message.Role == "system" {
				routedPrompt <- message.Content
				break
			}
		}
		w.Header().Set("Content-Type", "application/json")
		if _, err := w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`)); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(endpoint.Close)
	if _, err := s.PutModelConnection(ctx, store.ModelConnection{
		ID: "recall-local", Provider: "local", Endpoint: endpoint.URL, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	ask("recall-routed", `{"recall":{"knowledge":true},"modelPolicy":{"connectionId":"recall-local"}}`)
	select {
	case content := <-routedPrompt:
		if !strings.Contains(content, "allowed-evidence") || strings.Contains(content, "user@example.test") {
			t.Fatalf("routed recall supplied incorrect evidence: %s", content)
		}
	default:
		t.Fatal("local model connection did not receive a system prompt")
	}
	if len(embedding.seen) != 0 {
		t.Fatal("local-only connection triggered a remote embedding")
	}
}
