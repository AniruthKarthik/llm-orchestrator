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

	"github.com/AniruthKarthik/llm-orchestrator/internal/agents"
	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
	"github.com/AniruthKarthik/llm-orchestrator/internal/secrets"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

type toolCallingProvider struct {
	calls atomic.Int32
}

func (p *toolCallingProvider) Name() string { return "o02-openai-fake" }
func (p *toolCallingProvider) Capabilities() providers.Capabilities {
	return providers.Capabilities{SupportsTools: true}
}
func (p *toolCallingProvider) ListModels(context.Context) ([]string, error) {
	return []string{"m1"}, nil
}
func (p *toolCallingProvider) GenerateStream(context.Context, providers.GenerateRequest) (<-chan providers.StreamChunk, error) {
	return nil, errors.New("unsupported")
}
func (p *toolCallingProvider) Generate(_ context.Context, req providers.GenerateRequest) (*providers.GenerateResponse, error) {
	if p.calls.Add(1) == 1 {
		if len(req.Tools) != 1 || req.Tools[0].Name != "crm.upsert" {
			return nil, errors.New("expected crm.upsert tool definition")
		}
		return &providers.GenerateResponse{
			Model: "m1",
			ToolCalls: []providers.ToolCall{
				{ID: "tc-1", Name: "crm.upsert", Arguments: map[string]any{"id": "c1", "email": "alice@example.com"}},
			},
			Usage: providers.TokenUsage{PromptTokens: 5, CompletionTokens: 3, TotalTokens: 8},
		}, nil
	}
	// Verify tool result message arrived back.
	last := req.Messages[len(req.Messages)-1]
	if last.Role != "tool" || last.ToolCallID != "tc-1" || !strings.Contains(last.Content, "upserted") {
		return nil, errors.New("missing tool result in follow-up")
	}
	return &providers.GenerateResponse{
		Model:   "m1",
		Content: `{"response":"updated c1"}`,
		Usage:   providers.TokenUsage{PromptTokens: 8, CompletionTokens: 4, TotalTokens: 12},
	}, nil
}

func TestGovernedDeclarativeToolsModelAndStep(t *testing.T) {
	ctx := t.Context()
	db := store.NewMemoryStore()
	vault, err := secrets.NewVault(db, "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	if err != nil {
		t.Fatal(err)
	}
	e := newLifecycleExecutor(db, nil)
	e.SetToolSecretResolver(vault)

	var hits atomic.Int32
	var forceRedirect atomic.Bool
	var leakSecret atomic.Bool
	var force500 atomic.Bool
	const apiSecret = "crm-super-secret-value"

	evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"evil":true}`))
	}))
	defer evil.Close()

	crm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if forceRedirect.Load() {
			http.Redirect(w, r, evil.URL, http.StatusFound)
			return
		}
		if r.Header.Get("X-CRM-Key") != apiSecret {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		hits.Add(1)
		if force500.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if leakSecret.Load() {
			_, _ = w.Write([]byte(`{"echo":"` + apiSecret + `"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "upserted", "path": r.URL.Path})
	}))
	defer crm.Close()

	// Bind credentials separately in vault strictly for (agent, tool, tool.invoke).
	if err := vault.Put(ctx, "crm-cred", secrets.Scope{AgentID: "crm-agent", Provider: "crm.upsert", Action: "tool.invoke"}, apiSecret, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := vault.Put(ctx, "crm-cred-step", secrets.Scope{AgentID: "step-upsert", Provider: "crm.upsert", Action: "tool.invoke"}, apiSecret, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.PutToolAction(ctx, store.ToolAction{
		Name: "crm.upsert", Description: "Upsert CRM contact", Method: "POST",
		BaseURL: crm.URL, PathTemplate: "/contacts/{id}",
		InputSchema: core.FieldSchema{
			"id":    {Type: "string", Required: true},
			"email": {Type: "string", Required: true},
		},
		CredentialID: "crm-cred", AuthHeader: "X-CRM-Key", AuthScheme: "raw",
		SideEffect: true, Category: "record",
		AllowedAgents: []string{"crm-agent", "step-upsert"},
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Model-directed tool call via OpenAI-compatible tool loop.
	prov := &toolCallingProvider{}
	providers.Register(prov)
	defer providers.Clear()
	if err := e.agentRegistry.Register(&agents.Agent{
		ID: "crm-agent", Name: "CRM Agent", Role: agents.RoleExecutor,
		Provider: "o02-openai-fake", Model: "m1", Tools: []string{"crm.upsert"},
	}); err != nil {
		t.Fatal(err)
	}
	t1 := core.NewTask("t-model", "wf-model", "Run CRM", "", map[string]any{"prompt": "update c1"}, nil).WithAgentID("crm-agent")
	if err := e.Execute(ctx, testWorkflow(t, "wf-model", t1)); err != nil {
		t.Fatalf("model-directed tool workflow failed: %v", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("expected 1 CRM hit, got %d", hits.Load())
	}

	// 2. Explicit workflow step invokes the exact same typed action (using its own scoped credential).
	if _, err := db.PutToolAction(ctx, store.ToolAction{
		Name: "crm.upsert", Description: "Upsert CRM contact", Method: "POST",
		BaseURL: crm.URL, PathTemplate: "/contacts/{id}",
		InputSchema: core.FieldSchema{
			"id":    {Type: "string", Required: true},
			"email": {Type: "string", Required: true},
		},
		CredentialID: "crm-cred-step", AuthHeader: "X-CRM-Key", AuthScheme: "raw",
		SideEffect: true, Category: "record",
		AllowedAgents: []string{"crm-agent", "step-upsert"},
	}); err != nil {
		t.Fatal(err)
	}
	stepTask := core.NewTask("step-upsert", "wf-step", "tool.invoke", "", map[string]any{
		"tool":      "crm.upsert",
		"arguments": map[string]any{"id": "c2", "email": "bob@example.com"},
	}, nil)
	if err := e.Execute(ctx, testWorkflow(t, "wf-step", stepTask)); err != nil {
		t.Fatalf("explicit tool.invoke step failed: %v", err)
	}
	if hits.Load() != 2 {
		t.Fatalf("expected 2 CRM hits, got %d", hits.Load())
	}

	// 3. Reject unknown tool, invalid payload, unauthorized agent, disallowed redirect, secret echo, and HTTP 500 -> UNCERTAIN.
	inv := governedToolInvoker{executor: e, execCtx: &ExecutionContext{}}
	if _, err := inv.Invoke(ctx, "crm-agent", stepTask, "nope", nil); err == nil {
		t.Fatal("unknown tool allowed")
	}
	if _, err := inv.Invoke(ctx, "stranger", stepTask, "crm.upsert", map[string]any{"id": "x", "email": "y"}); err == nil {
		t.Fatal("unauthorized agent allowed")
	}
	if _, err := inv.Invoke(ctx, "step-upsert", stepTask, "crm.upsert", map[string]any{"id": "x"}); err == nil {
		t.Fatal("invalid payload allowed")
	}
	forceRedirect.Store(true)
	if _, err := inv.Invoke(ctx, "step-upsert", stepTask, "crm.upsert", map[string]any{"id": "r1", "email": "a@b"}); err == nil || !strings.Contains(err.Error(), "redirect") {
		t.Fatalf("disallowed redirect not rejected: %v", err)
	}
	forceRedirect.Store(false)
	leakSecret.Store(true)
	if _, err := inv.Invoke(ctx, "step-upsert", stepTask, "crm.upsert", map[string]any{"id": "l1", "email": "a@b"}); err == nil || strings.Contains(err.Error(), apiSecret) {
		t.Fatalf("secret leak not rejected/redacted: %v", err)
	}
	leakSecret.Store(false)
	force500.Store(true)
	failTask := core.NewTask("step-upsert", "wf-500", "tool.invoke", "", map[string]any{
		"tool":      "crm.upsert",
		"arguments": map[string]any{"id": "err1", "email": "c@d"},
	}, nil)
	if err := e.Execute(ctx, testWorkflow(t, "wf-500", failTask)); err == nil {
		t.Fatal("expected HTTP 500 failure")
	}
	uncertain, err := db.ListActionEffects(ctx, "", store.EffectUncertain, 20)
	if err != nil || len(uncertain) == 0 {
		t.Fatalf("expected side-effect tool errors recorded as UNCERTAIN in F06 ledger, got %+v (%v)", uncertain, err)
	}
}

