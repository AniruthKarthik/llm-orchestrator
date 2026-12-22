package executor

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

type fakeModelSecretResolver struct {
	secret string
	err    error
	called atomic.Int32
}

func (f *fakeModelSecretResolver) ResolveModelSecret(_ context.Context, _, _, _ string) (string, error) {
	f.called.Add(1)
	if f.err != nil {
		return "", f.err
	}
	return f.secret, nil
}

type nonLocalDecisionBackend struct{}

func (nonLocalDecisionBackend) Name() string  { return "remote-clf" }
func (nonLocalDecisionBackend) IsLocal() bool { return false }
func (nonLocalDecisionBackend) AllowsLLMFallback() bool {
	return true
}
func (nonLocalDecisionBackend) Classify(context.Context, DecisionBackendRequest) (DecisionBackendResponse, error) {
	return DecisionBackendResponse{Decision: true, Confidence: 0.99}, nil
}

func TestDecisionBackendHTTPClassifyAbstainConsensusAndEvaluate(t *testing.T) {
	ctx := t.Context()
	var authHeader string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authHeader = r.Header.Get("Authorization")
		var req DecisionBackendRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		text, _ := req.Payload["text"].(string)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(text, "refund"):
			_ = json.NewEncoder(w).Encode(DecisionBackendResponse{Decision: "billing", Confidence: 0.94, Model: "nli-v1", Version: "1.0"})
		case strings.Contains(text, "unclear"):
			_ = json.NewEncoder(w).Encode(DecisionBackendResponse{Abstain: true, Confidence: 0.25, Rationale: "insufficient evidence"})
		case strings.Contains(text, "low"):
			_ = json.NewEncoder(w).Encode(DecisionBackendResponse{Decision: "billing", Confidence: 0.4})
		case strings.Contains(text, "flag"):
			_ = json.NewEncoder(w).Encode(DecisionBackendResponse{Decision: true, Confidence: 0.91})
		default:
			_ = json.NewEncoder(w).Encode(DecisionBackendResponse{Decision: "support", Confidence: 0.88})
		}
	}))
	defer srv.Close()

	resolver := &fakeModelSecretResolver{secret: "vault-secret-token-xyz"}
	backend, err := NewHTTPDecisionBackend(HTTPDecisionBackendConfig{
		Name:         "mock-clf",
		Endpoint:     srv.URL,
		CredentialID: "clf-cred-1",
		LocalOnly:    true,
		Timeout:      2 * time.Second,
		Resolver:     resolver,
	})
	if err != nil {
		t.Fatal(err)
	}

	e, _ := newDecisionTestExecutor(t)
	e.SetDecisionBackend(backend)

	// Direct enum classification.
	task := core.NewTask("d1", "wf-clf", "decision.classify", "", map[string]any{"text": "customer wants refund"}, nil)
	spec := core.DecisionSpec{Kind: "enum", Labels: []string{"billing", "support"}, MinConfidence: 0.7, AllowAbstain: true, Backend: "classifier"}
	res, err := e.ExecuteDecision(ctx, nil, task, spec, task.Input)
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != DecisionOutcomeDecided || res.Decision != "billing" || res.Provider != "mock-clf" || res.Model != "nli-v1" {
		t.Fatalf("unexpected classify result: %+v", res)
	}
	if authHeader != "Bearer vault-secret-token-xyz" || resolver.called.Load() != 1 {
		t.Fatalf("expected vault bearer auth, got header=%q calls=%d", authHeader, resolver.called.Load())
	}

	// Explicit ABSTAIN does not trigger error or fallback.
	absRes, err := e.ExecuteDecision(ctx, nil, task, spec, map[string]any{"text": "unclear note"})
	if err != nil || absRes.Outcome != DecisionOutcomeAbstain || !absRes.Abstained || absRes.Decision != nil {
		t.Fatalf("unexpected abstain result: %+v err=%v", absRes, err)
	}

	// Low confidence below MinConfidence becomes ABSTAIN.
	lowRes, err := e.ExecuteDecision(ctx, nil, task, spec, map[string]any{"text": "low confidence"})
	if err != nil || lowRes.Outcome != DecisionOutcomeAbstain || !lowRes.Abstained {
		t.Fatalf("expected abstain on low confidence, got %+v err=%v", lowRes, err)
	}

	// decision.evaluate works with non-generative backend.
	report, err := e.EvaluateDecisionFixture(ctx, nil, task, spec, []LabeledExample{
		{ID: "1", Input: map[string]any{"text": "refund please"}, Expected: "billing"},
		{ID: "2", Input: map[string]any{"text": "unclear"}, Expected: "support"},
		{ID: "3", Input: map[string]any{"text": "how do I login"}, Expected: "support"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if report.Total != 3 || report.Correct != 2 || report.Abstained != 1 {
		t.Fatalf("unexpected eval report: %+v", report)
	}

	// Reviewer consensus voting still runs with classifier primary.
	revProv := &decisionFakeProvider{
		name: "clf-reviewer",
		reply: func(_ providers.GenerateRequest) string {
			return `{"decision":false,"confidence":0.95}`
		},
	}
	providers.Register(revProv)
	defer providers.Clear()
	boolSpec := core.DecisionSpec{
		Kind:      "bool",
		Backend:   "classifier",
		Reviewers: []core.DecisionReviewer{{ID: "r1", Provider: revProv.Name(), Model: "lite-1"}},
	}
	disRes, err := e.ExecuteDecision(ctx, nil, task, boolSpec, map[string]any{"text": "flag this"})
	if err != nil || !disRes.Disagreed || disRes.Outcome != DecisionOutcomeReview || len(disRes.Votes) != 2 {
		t.Fatalf("expected reviewer disagreement review, got %+v err=%v", disRes, err)
	}
}

func TestDecisionBackendTimeoutAndFallbackToLLM(t *testing.T) {
	ctx := t.Context()
	llm := &decisionFakeProvider{
		name: "clf-fallback-llm",
		reply: func(_ providers.GenerateRequest) string {
			return `{"decision":true,"confidence":0.87,"rationale":"fallback"}`
		},
	}
	providers.Register(llm)
	defer providers.Clear()

	var failMode atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch failMode.Load() {
		case 1:
			time.Sleep(150 * time.Millisecond)
		case 2:
			http.Error(w, "upstream boom", 500)
		}
		_ = json.NewEncoder(w).Encode(DecisionBackendResponse{Decision: false, Confidence: 0.9})
	}))
	defer srv.Close()

	e, _ := newDecisionTestExecutor(t)
	noFallback, err := NewHTTPDecisionBackend(HTTPDecisionBackendConfig{
		Name:          "clf-timeout",
		Endpoint:      srv.URL,
		Timeout:       40 * time.Millisecond,
		LocalOnly:     true,
		FallbackToLLM: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	e.SetDecisionBackend(noFallback)
	failMode.Store(1)
	task := core.NewTask("t1", "wf-to", "decision.classify", "", map[string]any{"text": "hi"}, nil)
	spec := core.DecisionSpec{Kind: "bool", Backend: "classifier"}
	if _, err := e.ExecuteDecision(ctx, nil, task, spec, task.Input); err == nil {
		t.Fatal("expected timeout error without fallback")
	}

	withFallback, err := NewHTTPDecisionBackend(HTTPDecisionBackendConfig{
		Name:          "clf-fb",
		Endpoint:      srv.URL,
		Timeout:       40 * time.Millisecond,
		LocalOnly:     true,
		FallbackToLLM: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	e.SetDecisionBackend(withFallback)
	task.Provider, task.Model = llm.Name(), "lite-1"

	// Timeout falls back to LLM.
	res, err := e.ExecuteDecision(ctx, nil, task, spec, task.Input)
	if err != nil || res.Outcome != DecisionOutcomeDecided || res.Decision != true || res.Provider != llm.Name() {
		t.Fatalf("expected timeout fallback to LLM, got %+v err=%v", res, err)
	}

	// HTTP 500 falls back to LLM.
	failMode.Store(2)
	res, err = e.ExecuteDecision(ctx, nil, task, spec, task.Input)
	if err != nil || res.Outcome != DecisionOutcomeDecided || res.Decision != true || res.Provider != llm.Name() {
		t.Fatalf("expected 500 fallback to LLM, got %+v err=%v", res, err)
	}
}

func TestDecisionBackendPrivacySSRFRedirectAndRedaction(t *testing.T) {
	// SSRF host allowlist rejection.
	if _, err := NewHTTPDecisionBackend(HTTPDecisionBackendConfig{
		Endpoint:     "https://evil.example.com/classify",
		AllowedHosts: []string{"clf.internal.example.com"},
	}); !errors.Is(err, ErrNotApplied) {
		t.Fatalf("expected SSRF allowlist rejection, got %v", err)
	}

	// local_only rejects remote host at constructor time.
	if _, err := NewHTTPDecisionBackend(HTTPDecisionBackendConfig{
		Endpoint:  "https://public.example.com/classify",
		LocalOnly: true,
	}); !errors.Is(err, ErrPrivacyViolation) {
		t.Fatalf("expected local_only privacy violation, got %v", err)
	}

	// local_only rejects non-local backend at execution time without falling back to LLM.
	llm := &decisionFakeProvider{
		name: "never-called",
		reply: func(_ providers.GenerateRequest) string {
			t.Fatal("must not fall back to LLM on privacy violation")
			return ""
		},
	}
	providers.Register(llm)
	defer providers.Clear()

	e, _ := newDecisionTestExecutor(t)
	e.SetDecisionBackend(nonLocalDecisionBackend{})
	privTask := core.NewTask("p1", "wf-priv", "decision.classify", "", map[string]any{"text": "secret"}, nil)
	privTask.Provider, privTask.Model = llm.Name(), "lite-1"
	privTask.Options = &core.ExecutionOptions{
		ModelPolicy: &core.ModelRoutingPolicy{Privacy: store.PrivacyLocalOnly},
	}
	if _, err := e.ExecuteDecision(t.Context(), nil, privTask, core.DecisionSpec{Kind: "bool", Backend: "classifier"}, privTask.Input); !errors.Is(err, ErrPrivacyViolation) {
		t.Fatalf("expected ErrPrivacyViolation, got %v", err)
	}

	// Credentialed redirect is rejected.
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(DecisionBackendResponse{Decision: true, Confidence: 0.9})
	}))
	defer targetSrv.Close()
	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, targetSrv.URL, http.StatusFound)
	}))
	defer redirSrv.Close()
	redirBackend, err := NewHTTPDecisionBackend(HTTPDecisionBackendConfig{
		Endpoint:     redirSrv.URL,
		CredentialID: "clf-cred",
		Resolver:     &fakeModelSecretResolver{secret: "top-secret-token"},
		LocalOnly:    true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := redirBackend.Classify(t.Context(), DecisionBackendRequest{Spec: core.DecisionSpec{Kind: "bool"}, Payload: map[string]any{"text": "x"}}); err == nil || strings.Contains(err.Error(), "top-secret-token") {
		t.Fatalf("expected redacted redirect rejection, got %v", err)
	}

	// External redaction strips secrets, emails, SSNs, and cards.
	redacted := redactDecisionPayload(map[string]any{
		"text":    "contact alice@example.com SSN 123-45-6789 key sk-1234567890123456",
		"api_key": "raw-secret",
	}, false)
	txt, _ := redacted["text"].(string)
	if strings.Contains(txt, "alice@example.com") || strings.Contains(txt, "123-45-6789") || strings.Contains(txt, "sk-1234567890123456") {
		t.Fatalf("expected PII/secret redaction, got %q", txt)
	}
	if redacted["api_key"] != "[REDACTED]" {
		t.Fatalf("expected api_key redacted, got %v", redacted["api_key"])
	}
}

