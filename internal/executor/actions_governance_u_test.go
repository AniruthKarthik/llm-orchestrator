package executor

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/agents"
	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func TestB04AutomationAndSandboxGovernance(t *testing.T) {
	var hits atomic.Int32
	var fail500 atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if fail500.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"status":"done"}`))
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)

	ctx := t.Context()
	st := store.NewMemoryStore()
	exec := NewExecutor(NewWorkerRegistry(), agents.NewAgentRegistry(), core.NewMemoryRegistry(), core.NewToolRegistry(), core.NewToolPolicy(), events.NewEventBus(32), st)

	// 1. automation.invoke pauses for approval with valid "publish" category and redacts secrets in preview (incl. webhookUrl).
	tAuto := core.NewTask("a1", "wf-b04-gov", "automation.invoke", "", map[string]any{
		"provider":          "n8n",
		"webhookUrl":        srv.URL + "?token=url-secret-xyz",
		"allowedHosts":      []any{u.Host},
		"allowLoopbackTest": true,
		"correlationId":     "corr-gov-1",
		"payload": map[string]any{
			"token": "top-secret-webhook-token",
			"note":  "hello",
		},
	}, nil).WithApproval(true)
	wf := testWorkflow(t, "wf-b04-gov", tAuto)

	done := make(chan error, 1)
	go func() { done <- exec.Execute(ctx, wf) }()

	var approval store.ApprovalRecord
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		pending := exec.PendingApprovals()
		if len(pending) > 0 {
			approval = pending[0]
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if approval.ID == "" {
		t.Fatal("expected pending approval for automation.invoke")
	}
	if approval.Category != "publish" || approval.Operation != "automation.invoke" {
		t.Fatalf("unexpected descriptor: %+v", approval)
	}
	if strings.Contains(approval.Preview, "top-secret-webhook-token") || strings.Contains(approval.Preview, "url-secret-xyz") || !strings.Contains(approval.Preview, "[REDACTED]") {
		t.Fatalf("expected secret redacted in automation preview, got %s", approval.Preview)
	}
	if hits.Load() != 0 {
		t.Fatalf("webhook must not be called before approval, hits=%d", hits.Load())
	}

	// Tampered digest rejected.
	if err := exec.DecideApprovalWithOptions(WithActor(ctx, "approver"), wf.ID, tAuto.ID, approval.ID, true, "tampered", ""); err == nil {
		t.Fatal("expected tampered digest rejection")
	}
	if err := exec.DecideApprovalWithOptions(WithActor(ctx, "approver"), wf.ID, tAuto.ID, approval.ID, true, approval.ParamDigest, "ok"); err != nil {
		t.Fatalf("approve failed: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("workflow failed after approval: %v", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("expected 1 webhook call, got %d", hits.Load())
	}

	// 2. automation.invoke 500 marks action_effects UNCERTAIN; missing allowlist marks NOT_APPLIED.
	fail500.Store(true)
	tUnc := core.NewTask("a2", "wf-b04-unc", "automation.invoke", "", map[string]any{
		"provider": "make", "webhookUrl": srv.URL, "allowedHosts": []any{u.Host}, "allowLoopbackTest": true,
	}, nil)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-b04-unc", tUnc)); !errors.Is(err, store.ErrEffectUncertain) && !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatalf("expected UNCERTAIN on 500, got %v", err)
	}
	effs, _ := st.ListActionEffects(ctx, "", store.EffectUncertain, 20)
	if len(effs) != 1 || effs[0].Category != "publish" {
		t.Fatalf("expected 1 UNCERTAIN publish effect, got %+v", effs)
	}

	// 3. sandbox.run pauses for approval with valid "record" category; denied high-risk write records NOT_APPLIED (not UNCERTAIN).
	fail500.Store(false)
	tSb := core.NewTask("s1", "wf-b04-sb", "sandbox.run", "", map[string]any{
		"kind": "script", "fixtureUrl": srv.URL, "allowedHosts": []any{u.Host}, "allowLoopbackTest": true, "action": "delete",
	}, nil)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-b04-sb", tSb)); !errors.Is(err, ErrNotApplied) {
		t.Fatalf("expected ErrNotApplied for denied high-risk write, got %v", err)
	}
	uncAfter, _ := st.ListActionEffects(ctx, "", store.EffectUncertain, 20)
	if len(uncAfter) != 1 {
		t.Fatalf("denied sandbox write must not become UNCERTAIN, got %+v", uncAfter)
	}

	// Approved sandbox.run uses "record" category.
	tSbOK := core.NewTask("s2", "wf-b04-sb-ok", "sandbox.run", "", map[string]any{
		"kind": "browser", "fixtureUrl": srv.URL, "allowedHosts": []any{u.Host}, "allowLoopbackTest": true,
	}, nil).WithApproval(true)
	wfSb := testWorkflow(t, "wf-b04-sb-ok", tSbOK)
	doneSb := make(chan error, 1)
	go func() { doneSb <- exec.Execute(ctx, wfSb) }()
	var sbApproval store.ApprovalRecord
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		for _, p := range exec.PendingApprovals() {
			if p.WorkflowID == wfSb.ID {
				sbApproval = p
			}
		}
		if sbApproval.ID != "" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if sbApproval.Category != "record" || sbApproval.Operation != "sandbox.run" {
		t.Fatalf("unexpected sandbox approval descriptor: %+v", sbApproval)
	}
	if err := exec.DecideApprovalWithOptions(WithActor(ctx, "approver"), wfSb.ID, tSbOK.ID, sbApproval.ID, true, sbApproval.ParamDigest, "ok"); err != nil {
		t.Fatal(err)
	}
	if err := <-doneSb; err != nil {
		t.Fatalf("sandbox approved run failed: %v", err)
	}
}
