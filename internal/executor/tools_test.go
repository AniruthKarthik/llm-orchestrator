package executor

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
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
	calls      atomic.Int32
	secondTool bool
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
		calls := []providers.ToolCall{{ID: "tc-1", Name: "crm.upsert", Arguments: map[string]any{"id": "c1", "email": "alice@example.com"}}}
		if p.secondTool {
			calls = append(calls, providers.ToolCall{ID: "tc-2", Name: "crm.upsert", Arguments: map[string]any{"id": "c2", "email": "bob@example.com"}})
		}
		return &providers.GenerateResponse{
			Model:     "m1",
			ToolCalls: calls,
			Usage:     providers.TokenUsage{PromptTokens: 5, CompletionTokens: 3, TotalTokens: 8},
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
	e := newLifecycleExecutor(db, nil).WithConcurrencyLimit(1)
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
	enrollToolCredential(t, db, vault, "crm.upsert", "crm-agent", apiSecret)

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
	modelCtx, stop := context.WithTimeout(WithActor(ctx, "requester"), 5*time.Second)
	defer stop()
	modelWorkflow := testWorkflow(t, "wf-model", t1)
	modelDone := make(chan error, 1)
	go func() { modelDone <- e.Execute(modelCtx, modelWorkflow) }()
	approval := awaitModelToolApproval(t, modelCtx, e, modelDone)
	if hits.Load() != 0 {
		t.Fatal("model-directed tool dispatched before approval")
	}
	if approval.Operation != "tool:crm.upsert" || approval.RequestedBy != "requester" ||
		!strings.Contains(approval.Preview, "alice@example.com") || approval.ParamDigest == "" {
		t.Fatalf("approval lacks the concrete tool operation: %+v", approval)
	}
	if err := e.registry.Register("independent-step", testWorker(func(context.Context, *ExecutionContext, *core.Task) (map[string]any, error) {
		return map[string]any{"ok": true}, nil
	})); err != nil {
		t.Fatal(err)
	}
	unrelatedCtx, release := context.WithTimeout(ctx, 2*time.Second)
	defer release()
	independent := testWorkflow(t, "independent", core.NewTask("independent-step", "independent", "independent-step", "", nil, nil))
	if err := e.Execute(unrelatedCtx, independent); err != nil {
		t.Fatalf("approval wait retained the sole execution permit: %v", err)
	}
	approver := WithActor(modelCtx, "owner")
	if err := e.DecideApprovalWithOptions(approver, modelWorkflow.ID, t1.ID, approval.ID, true, "wrong", ""); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("approval with a stale digest returned %v", err)
	}
	if err := e.DecideApprovalWithOptions(approver, modelWorkflow.ID, t1.ID, approval.ID, true, approval.ParamDigest, "approved"); err != nil {
		t.Fatal(err)
	}
	if err := <-modelDone; err != nil {
		t.Fatalf("approved model tool failed: %v", err)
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
	enrollToolCredential(t, db, vault, "crm.upsert", "step-upsert", apiSecret)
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

func TestModelToolWriteWaitsForBoundApproval(t *testing.T) {
	for _, tc := range []struct {
		name   string
		want   error
		status string
		hits   int32
	}{
		{"rejected", ErrApprovalRejected, store.ApprovalRejected, 0},
		{"expired", ErrApprovalExpired, store.ApprovalExpired, 0},
		{"canceled", context.Canceled, store.ApprovalExpired, 0},
		{"replaced registration", ErrApprovalInvalidated, store.ApprovalInvalidated, 0},
		{"redirect", ErrOutcomeUncertain, store.ApprovalApproved, 1},
		{"separate approval for next arguments", ErrApprovalRejected, store.ApprovalRejected, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := store.NewMemoryStore()
			e := newLifecycleExecutor(db, nil)
			var hits, redirects atomic.Int32
			crm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/redirected" {
					redirects.Add(1)
				} else {
					hits.Add(1)
					if tc.name == "redirect" {
						http.Redirect(w, r, "/redirected", http.StatusTemporaryRedirect)
						return
					}
				}
				_, _ = io.WriteString(w, `{"status":"upserted"}`)
			}))
			defer crm.Close()
			prov := &toolCallingProvider{secondTool: tc.name == "separate approval for next arguments"}
			providers.Register(prov)
			t.Cleanup(providers.Clear)
			if err := e.agentRegistry.Register(&agents.Agent{
				ID: "crm-agent", Name: "CRM Agent", Role: agents.RoleExecutor,
				Provider: prov.Name(), Model: "m1", Tools: []string{"crm.upsert"},
			}); err != nil {
				t.Fatal(err)
			}
			action := store.ToolAction{
				Name: "crm.upsert", Description: "Upsert CRM contact", Method: http.MethodPost,
				BaseURL: crm.URL, PathTemplate: "/contacts/{id}",
				InputSchema: core.FieldSchema{
					"id": {Type: "string", Required: true}, "email": {Type: "string", Required: true},
				},
				AllowedAgents: []string{"crm-agent"},
			}
			if _, err := db.PutToolAction(t.Context(), action); err != nil {
				t.Fatal(err)
			}
			task := core.NewTask("task", "wf", "Run CRM", "", nil, nil).WithAgentID("crm-agent")
			if tc.name == "expired" {
				task.Options = &core.ExecutionOptions{Action: &core.ActionPolicy{Category: "record", ApprovalTTLMs: 100}}
			}
			ctx, cancel := context.WithTimeout(WithActor(t.Context(), "requester"), 5*time.Second)
			defer cancel()
			wf := testWorkflow(t, task.WorkflowID, task)
			done := make(chan error, 1)
			go func() { done <- e.Execute(ctx, wf) }()
			approval := awaitModelToolApproval(t, ctx, e, done)
			decide := func(approval Approval, allow bool) {
				t.Helper()
				if err := e.DecideApprovalWithOptions(WithActor(ctx, "owner"), wf.ID, task.ID, approval.ID, allow, approval.ParamDigest, ""); err != nil {
					t.Fatal(err)
				}
			}
			switch tc.name {
			case "rejected":
				decide(approval, false)
			case "canceled":
				cancel()
			case "replaced registration":
				action.PathTemplate = "/replacement/{id}"
				if _, err := db.PutToolAction(ctx, action); err != nil {
					t.Fatal(err)
				}
				decide(approval, true)
			case "redirect":
				decide(approval, true)
			case "separate approval for next arguments":
				decide(approval, true)
				next := awaitModelToolApproval(t, ctx, e, done)
				if next.ID == approval.ID || next.ParamDigest == approval.ParamDigest || !strings.Contains(next.Preview, "bob@example.com") {
					t.Fatalf("second invocation reused the first approval: %+v", next)
				}
				approval = next
				decide(next, false)
			}
			if err := <-done; !errors.Is(err, tc.want) {
				t.Fatalf("run error = %v, want %v", err, tc.want)
			}
			if hits.Load() != tc.hits || redirects.Load() != 0 || prov.calls.Load() != 1 {
				t.Fatalf("request counts = %d dispatched, %d redirected, %d model rounds", hits.Load(), redirects.Load(), prov.calls.Load())
			}
			records, err := db.ListApprovals(t.Context(), tc.status, 10)
			if err != nil || len(records) != 1 || records[0].ID != approval.ID {
				t.Fatalf("missing %s approval %s: %+v (%v)", tc.status, approval.ID, records, err)
			}
			if tc.name == "expired" {
				effects, err := db.ListActionEffects(t.Context(), approval.RunID, store.EffectUncertain, 10)
				if err != nil || len(effects) != 0 {
					t.Fatalf("expired approval was treated as an ambiguous tool outcome: %+v (%v)", effects, err)
				}
			}
			if tc.name == "redirect" {
				effects, err := db.ListActionEffects(t.Context(), approval.RunID, store.EffectUncertain, 10)
				if err != nil || len(effects) != 1 || effects[0].ApprovalID != approval.ID || effects[0].ParamDigest != approval.ParamDigest {
					t.Fatalf("effect not tied to concrete approval: %+v (%v)", effects, err)
				}
			}
		})
	}
}

type failingToolReceiptStore struct {
	store.Store
}

func (s failingToolReceiptStore) FinishActionEffect(ctx context.Context, key, status, ref string, result map[string]any, message string) (store.ActionEffect, error) {
	if status == store.EffectSucceeded {
		return store.ActionEffect{}, store.ErrUnavailable
	}
	return s.Store.FinishActionEffect(ctx, key, status, ref, result, message)
}

func TestToolUncertaintyStopsExecution(t *testing.T) {
	for _, test := range []struct {
		name           string
		direct         bool
		loseReceipt    bool
		cancelInFlight bool
	}{
		{name: "model transport outcome"},
		{name: "model lost receipt", loseReceipt: true},
		{name: "direct lost receipt", direct: true, loseReceipt: true},
		{name: "canceled in flight", direct: true, cancelInFlight: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			db := store.NewMemoryStore()
			var st store.Store = db
			if test.loseReceipt {
				st = failingToolReceiptStore{Store: db}
			}
			exec := newLifecycleExecutor(st, nil)
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if test.cancelInFlight {
					if _, err := io.Copy(io.Discard, r.Body); err != nil {
						t.Errorf("read test request: %v", err)
					}
					cancel()
					select {
					case <-r.Context().Done():
					case <-time.After(2 * time.Second):
						t.Error("server did not observe the client's cancellation")
					}
					return
				}
				if !test.loseReceipt {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				_, _ = w.Write([]byte("{\"status\":\"upserted\"}"))
			}))
			t.Cleanup(server.Close)
			if _, err := db.PutToolAction(ctx, store.ToolAction{
				Name: "crm.upsert", Method: http.MethodPost, BaseURL: server.URL,
				InputSchema: core.FieldSchema{"id": {Type: "string"}, "email": {Type: "string"}},
				SideEffect:  true, Category: "record", AllowedAgents: []string{"tool-agent", "task"},
			}); err != nil {
				t.Fatal(err)
			}

			prov := &toolCallingProvider{secondTool: true}
			var task *core.Task
			if test.direct {
				task = core.NewTask("task", "wf", "tool.invoke", "", map[string]any{
					"tool": "crm.upsert", "arguments": map[string]any{"id": "c1", "email": "user@example.test"},
				}, nil)
			} else {
				providers.Register(prov)
				t.Cleanup(providers.Clear)
				if err := exec.agentRegistry.Register(&agents.Agent{
					ID: "tool-agent", Name: "Tool agent", Provider: prov.Name(), Model: "m1", Tools: []string{"crm.upsert"},
				}); err != nil {
					t.Fatal(err)
				}
				task = core.NewTask("task", "wf", "Call the tool", "", nil, nil).WithAgentID("tool-agent")
			}
			task.WithRetryPolicy(core.RetryPolicy{MaxRetries: 2, Strategy: core.RetryStrategyImmediate})
			task.WithFailurePolicy(core.FailurePolicyContinueOnFailure)
			wf := testWorkflow(t, "wf", task)
			var err error
			if test.direct {
				err = exec.Execute(ctx, wf)
			} else {
				done := make(chan error, 1)
				go func() { done <- exec.Execute(ctx, wf) }()
				pending := awaitModelToolApproval(t, ctx, exec, done)
				if err := exec.DecideApprovalWithOptions(ctx, wf.ID, task.ID, pending.ID, true, pending.ParamDigest, ""); err != nil {
					t.Fatal(err)
				}
				err = <-done
			}
			if !errors.Is(err, store.ErrEffectUncertain) {
				t.Errorf("expected uncertain outcome, got %v", err)
			}
			if calls.Load() != 1 {
				t.Errorf("tool calls = %d, want 1", calls.Load())
			}
			effects, err := db.ListActionEffects(t.Context(), wf.RunID, store.EffectUncertain, 10)
			if err != nil || len(effects) != 1 {
				t.Errorf("durable uncertain effects = %+v, err = %v", effects, err)
			}
			if task.Attempt != 1 {
				t.Errorf("task attempts = %d, want 1", task.Attempt)
			}
			if !test.direct {
				if prov.calls.Load() != 1 {
					t.Errorf("model rounds = %d, want 1", prov.calls.Load())
				}
				totals, err := db.ReadTokenTotals(t.Context())
				if err != nil || len(totals) != 1 || totals[0].TotalTokens != 8 {
					t.Errorf("usage from the completed model round = %+v, err = %v", totals, err)
				}
			}
		})
	}
}

func awaitModelToolApproval(t *testing.T, ctx context.Context, e *Executor, done <-chan error) Approval {
	t.Helper()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		if pending := e.PendingApprovals(); len(pending) > 0 {
			return pending[0]
		}
		select {
		case err := <-done:
			t.Fatalf("workflow returned before requesting tool approval: %v", err)
		case <-ctx.Done():
			t.Fatalf("tool approval did not arrive: %v", ctx.Err())
		case <-ticker.C:
		}
	}
}
func enrollToolCredential(t *testing.T, db store.Store, vault *secrets.Vault, name, agent, secret string) {
	t.Helper()
	action, err := db.GetToolAction(t.Context(), name)
	if err != nil {
		t.Fatal(err)
	}
	target, err := url.Parse(action.BaseURL)
	if err != nil {
		t.Fatal(err)
	}
	if err := vault.EnrollToolSecret(t.Context(), action.CredentialID, secrets.Scope{
		AgentID: agent, Provider: name, Action: "tool.invoke",
		Destination: store.HTTPOrigin(target), ActionRevision: action.ActionRevision,
	}, secret, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
}

func TestToolRevisionRequiresCredentialEnrollment(t *testing.T) {
	ctx := t.Context()
	db := store.NewMemoryStore()
	e := newLifecycleExecutor(db, nil)
	vault, err := secrets.NewVault(db, "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	if err != nil {
		t.Fatal(err)
	}
	e.SetToolSecretResolver(vault)
	var requests atomic.Int32
	var redirect atomic.Bool
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if redirect.Load() && r.URL.Path != "/followed" {
			http.Redirect(w, r, "/followed", http.StatusFound)
			return
		}
		if r.Header.Get("Authorization") != "Bearer fixture-secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer service.Close()

	action, err := db.PutToolAction(ctx, store.ToolAction{
		Name: "directory.read", Method: "GET", BaseURL: service.URL, PathTemplate: "/original",
		CredentialID: "directory-credential", AllowedAgents: []string{"agent"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := vault.Put(ctx, action.CredentialID, secrets.Scope{
		AgentID: "agent", Provider: action.Name, Action: "tool.invoke",
	}, "fixture-secret", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	action.PathTemplate = "/revised"
	if _, err := db.PutToolAction(ctx, action); err != nil {
		t.Fatal(err)
	}
	invoker := governedToolInvoker{executor: e}
	task := core.NewTask("step", "workflow", "tool.invoke", "", nil, nil)
	if _, err := invoker.Invoke(ctx, "agent", task, action.Name, nil); !errors.Is(err, ErrNotApplied) {
		t.Errorf("revised action was allowed with an unenrolled credential: %v", err)
	}
	if got := requests.Load(); got != 0 {
		t.Fatalf("unenrolled action dispatched %d requests", got)
	}
	enrollToolCredential(t, db, vault, action.Name, "agent", "fixture-secret")
	if _, err := invoker.Invoke(ctx, "agent", task, action.Name, nil); err != nil {
		t.Fatalf("enrolled action failed: %v", err)
	}
	redirect.Store(true)
	if _, err := invoker.Invoke(ctx, "agent", task, action.Name, nil); err == nil || !strings.Contains(err.Error(), "redirect") {
		t.Fatalf("credentialed same-origin redirect was not rejected: %v", err)
	}
	if err := db.DeleteToolAction(ctx, action.Name); err != nil {
		t.Fatal(err)
	}
	if _, err := db.PutToolAction(ctx, action); err != nil {
		t.Fatal(err)
	}
	if _, err := invoker.Invoke(ctx, "agent", task, action.Name, nil); !errors.Is(err, ErrNotApplied) {
		t.Fatalf("recreated action accepted the previous enrollment: %v", err)
	}
	if got := requests.Load(); got != 2 {
		t.Fatalf("want two direct requests, got %d", got)
	}

}
