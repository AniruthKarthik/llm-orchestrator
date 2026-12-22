package executor

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/AniruthKarthik/llm-orchestrator/internal/agents"
	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

type fakeEmbeddingProvider struct {
	local bool
	seen  []string
	err   error
	vecFn func(string) []float32
}

func (f *fakeEmbeddingProvider) Name() string  { return "fake-embed" }
func (f *fakeEmbeddingProvider) IsLocal() bool { return f.local }
func (f *fakeEmbeddingProvider) Model() string { return "embed-1" }
func (f *fakeEmbeddingProvider) Embed(_ context.Context, texts []string) ([][]float32, error) {
	if f.err != nil {
		return nil, f.err
	}
	f.seen = append(f.seen, texts...)
	out := make([][]float32, len(texts))
	for i, t := range texts {
		out[i] = f.vecFn(t)
	}
	return out, nil
}

func TestHybridRAGRankingACLIsolationFallbackAndPrivacyGuard(t *testing.T) {
	ctx := t.Context()
	s := store.NewMemoryStore()
	e := NewExecutor(NewWorkerRegistry(), agents.NewAgentRegistry(), core.NewMemoryRegistry(), core.NewToolRegistry(), core.NewToolPolicy(), events.NewEventBus(32), s)

	vecFn := func(text string) []float32 {
		lower := strings.ToLower(text)
		switch {
		case strings.Contains(lower, "automobile"), strings.Contains(lower, "car"):
			return []float32{1, 0}
		default:
			return []float32{0, 1}
		}
	}
	localEmb := &fakeEmbeddingProvider{local: true, vecFn: vecFn}
	e.SetEmbeddingProvider(localEmb)

	idx := knowledgeWorker{executor: e, operation: "knowledge.index"}
	srch := knowledgeWorker{executor: e, operation: "knowledge.search"}

	// Index two documents: one restricted to alice, one public semantic match.
	if _, err := idx.Execute(WithActor(ctx, "owner"), nil, core.NewTask("i1", "wf", "knowledge.index", "", map[string]any{
		"sourceType":     "manual",
		"sourceId":       "secret-car",
		"title":          "Executive Vehicle Fleet",
		"text":           "The executive automobile lease renewal is due in March.",
		"allowedMembers": []any{"alice"},
	}, nil)); err != nil {
		t.Fatal(err)
	}
	if _, err := idx.Execute(WithActor(ctx, "owner"), nil, core.NewTask("i2", "wf", "knowledge.index", "", map[string]any{
		"sourceType": "manual",
		"sourceId":   "public-car",
		"title":      "Public Fleet Note",
		"text":       "Every company automobile receives scheduled maintenance.",
	}, nil)); err != nil {
		t.Fatal(err)
	}
	if _, err := idx.Execute(WithActor(ctx, "owner"), nil, core.NewTask("i3", "wf", "knowledge.index", "", map[string]any{
		"sourceType": "manual",
		"sourceId":   "public-lunch",
		"title":      "Cafeteria Menu",
		"text":       "Fresh soup and salad are served daily at noon.",
	}, nil)); err != nil {
		t.Fatal(err)
	}

	// Register bob as a reader; bob must NOT see alice's restricted document.
	if err := s.CreateMember(ctx, store.Member{ID: "bob", Role: "reader", Kind: "user", KeyDigest: "bob-digest"}); err != nil {
		t.Fatal(err)
	}
	bobRes, err := srch.Execute(WithActor(ctx, "bob"), nil, core.NewTask("s1", "wf", "knowledge.search", "", map[string]any{
		"query": "car",
	}, nil))
	if err != nil {
		t.Fatal(err)
	}
	hits := bobRes["hits"].([]store.KnowledgeHit)
	if len(hits) != 1 || hits[0].SourceID != "public-car" {
		t.Fatalf("expected ACL-isolated semantic hit public-car for bob, got %+v", hits)
	}

	// Graceful fallback to BM25 when embedding provider fails.
	e.SetEmbeddingProvider(&fakeEmbeddingProvider{local: true, err: errors.New("embedding service down")})
	bmRes, err := srch.Execute(WithActor(ctx, "bob"), nil, core.NewTask("s2", "wf", "knowledge.search", "", map[string]any{
		"query": "cafeteria soup",
	}, nil))
	if err != nil {
		t.Fatal(err)
	}
	bmHits := bmRes["hits"].([]store.KnowledgeHit)
	if len(bmHits) != 1 || bmHits[0].SourceID != "public-lunch" {
		t.Fatalf("expected BM25 fallback hit public-lunch, got %+v", bmHits)
	}

	// Non-local embedding provider triggers secret/PII redaction and fails closed under local_only.
	extEmb := &fakeEmbeddingProvider{local: false, vecFn: vecFn}
	e.SetEmbeddingProvider(extEmb)
	if _, err := idx.Execute(WithActor(ctx, "owner"), nil, core.NewTask("i4", "wf", "knowledge.index", "", map[string]any{
		"sourceType": "manual",
		"sourceId":   "pii-note",
		"title":      "Contact",
		"text":       "Reach alice@example.com SSN 123-45-6789 key sk-1234567890123456",
	}, nil)); err != nil {
		t.Fatal(err)
	}
	if len(extEmb.seen) != 1 || strings.Contains(extEmb.seen[0], "alice@example.com") || strings.Contains(extEmb.seen[0], "123-45-6789") || strings.Contains(extEmb.seen[0], "sk-1234567890123456") {
		t.Fatalf("expected PII/secret redaction before external embedding, got %+v", extEmb.seen)
	}

	privTask := core.NewTask("s3", "wf", "knowledge.search", "", map[string]any{"query": "secret"}, nil)
	privTask.Options = &core.ExecutionOptions{ModelPolicy: &core.ModelRoutingPolicy{Privacy: store.PrivacyLocalOnly}}
	if _, err := srch.Execute(WithActor(ctx, "bob"), nil, privTask); !errors.Is(err, ErrPrivacyViolation) {
		t.Fatalf("expected ErrPrivacyViolation under local_only, got %v", err)
	}

	// External HTTP embedding constructor enforces HTTPS / local_only.
	if _, err := providers.NewHTTPEmbeddingProvider(providers.HTTPEmbeddingConfig{
		BaseURL: "https://api.example.com/v1", LocalOnly: true,
	}); !errors.Is(err, providers.ErrEmbeddingPrivacyViolation) {
		t.Fatalf("expected ErrEmbeddingPrivacyViolation, got %v", err)
	}
}

