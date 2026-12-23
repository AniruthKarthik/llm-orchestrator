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
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func TestAutomationBridgeAndSandboxIsolationBoundsCancellation(t *testing.T) {
	var autoMode, autoCalls atomic.Int32
	var gotCorr atomic.Value
	autoSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		autoCalls.Add(1)
		gotCorr.Store(r.Header.Get("X-Orch-Correlation-ID"))
		b, _ := io.ReadAll(r.Body)
		var env map[string]any
		_ = json.Unmarshal(b, &env)
		w.Header().Set("Content-Type", "application/json")
		switch autoMode.Load() {
		case 1:
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"accepted":true,"correlationId":"` + env["correlationId"].(string) + `"}`))
		case 2:
			w.WriteHeader(http.StatusInternalServerError)
		default:
			_, _ = w.Write([]byte(`{"ok":true,"correlationId":"` + env["correlationId"].(string) + `","secret":"drop"}`))
		}
	}))
	defer autoSrv.Close()
	au, _ := url.Parse(autoSrv.URL)

	fixSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			select {
			case <-r.Context().Done():
				return
			case <-time.After(3 * time.Second):
			}
		}
		_, _ = w.Write([]byte(strings.Repeat("A", 1000) + " Bearer leaked-sandbox-token"))
	}))
	defer fixSrv.Close()
	fu, _ := url.Parse(fixSrv.URL)

	ctx := t.Context()
	s := store.NewMemoryStore()
	exec := NewExecutor(NewWorkerRegistry(), agents.NewAgentRegistry(), core.NewMemoryRegistry(), core.NewToolRegistry(), core.NewToolPolicy(), events.NewEventBus(32), s)

	// 1. Automation bridge sync 200 & async 202 with correlationId; denied host & metadata IP rejected.
	for name, input := range map[string]map[string]any{
		"missing allowlist": {"provider": "n8n", "webhookUrl": autoSrv.URL, "allowLoopbackTest": true},
		"metadata blocked":  {"provider": "make", "webhookUrl": "https://169.254.169.254/hook", "allowedHosts": []any{"169.254.169.254"}},
		"bad provider":      {"provider": "unknown", "webhookUrl": autoSrv.URL, "allowedHosts": []any{au.Host}, "allowLoopbackTest": true},
	} {
		if err := exec.Execute(ctx, testWorkflow(t, "wf-ab", core.NewTask("a", "wf-ab", "automation.invoke", "", input, nil))); err == nil {
			t.Fatalf("%s: expected error", name)
		}
	}

	syncTask := core.NewTask("a1", "wf-a1", "automation.invoke", "", map[string]any{
		"provider": "n8n", "webhookUrl": autoSrv.URL, "allowedHosts": []any{au.Host}, "allowLoopbackTest": true,
		"correlationId": "corr-123", "payload": map[string]any{"lead": "acme"},
	}, nil)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-a1", syncTask)); err != nil {
		t.Fatalf("automation.invoke sync failed: %v", err)
	}
	if gotCorr.Load() != "corr-123" || syncTask.Output["status"] != "completed" {
		t.Fatalf("unexpected sync result: corr=%v out=%#v", gotCorr.Load(), syncTask.Output)
	}
	autoMode.Store(1)
	asyncTask := core.NewTask("a2", "wf-a2", "automation.invoke", "", map[string]any{
		"provider": "zapier", "webhookUrl": autoSrv.URL, "allowedHosts": []any{au.Host}, "allowLoopbackTest": true,
		"callbackUrl": "https://orch.example/api/v1/triggers/tr-1/events",
	}, nil)
	asyncTask.RetryPolicy = &core.RetryPolicy{MaxRetries: 2}
	asyncWorkflow := testWorkflow(t, "wf-a2", asyncTask)
	if err := exec.Execute(ctx, asyncWorkflow); !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatalf("HTTP 202 completed workflow instead of leaving its effect unresolved: %v", err)
	}
	if autoCalls.Load() != 2 || len(asyncTask.GetOutput()) != 0 {
		t.Fatalf("accepted automation was retried or published as a completed output: %d calls, %#v", autoCalls.Load(), asyncTask.GetOutput())
	}
	effects, lookupErr := s.ListActionEffects(ctx, asyncWorkflow.RunID, store.EffectUncertain, 10)
	if lookupErr != nil || len(effects) != 1 || effects[0].ExternalRef == "" || effects[0].ExternalRef != gotCorr.Load() {
		t.Fatalf("accepted automation did not retain its correlation: %+v (%v)", effects, lookupErr)
	}
	autoMode.Store(2)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-a3", core.NewTask("a3", "wf-a3", "automation.invoke", "", map[string]any{
		"provider": "make", "webhookUrl": autoSrv.URL, "allowedHosts": []any{au.Host}, "allowLoopbackTest": true,
	}, nil))); !errors.Is(err, store.ErrEffectUncertain) && !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatalf("expected UNCERTAIN on webhook 500, got %v", err)
	}

	// 2. Sandbox denies missing allowlist, wrong host, and high-risk writes unless authorized.
	for name, input := range map[string]map[string]any{
		"no allowlist":    {"kind": "browser", "fixtureUrl": fixSrv.URL, "allowLoopbackTest": true},
		"disallowed host": {"kind": "browser", "fixtureUrl": fixSrv.URL, "allowedHosts": []any{"evil.example"}, "allowLoopbackTest": true},
		"DELETE denied":   {"kind": "browser", "fixtureUrl": fixSrv.URL, "allowedHosts": []any{fu.Host}, "allowLoopbackTest": true, "method": "DELETE"},
		"transfer denied": {"kind": "script", "fixtureUrl": fixSrv.URL, "allowedHosts": []any{fu.Host}, "allowLoopbackTest": true, "action": "transfer"},
	} {
		if err := exec.Execute(ctx, testWorkflow(t, "wf-sb", core.NewTask("s", "wf-sb", "sandbox.run", "", input, nil))); !errors.Is(err, ErrNotApplied) {
			t.Fatalf("%s: expected ErrNotApplied, got %v", name, err)
		}
	}

	// 3. Sandbox enforces bounded output truncation and redaction.
	sb := core.NewTask("s1", "wf-sb-ok", "sandbox.run", "", map[string]any{
		"kind": "browser", "fixtureUrl": fixSrv.URL, "allowedHosts": []any{fu.Host}, "allowLoopbackTest": true,
		"maxOutputBytes": 200,
	}, nil)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-sb-ok", sb)); err != nil {
		t.Fatalf("sandbox.run failed: %v", err)
	}
	if sb.Output["truncated"] != true || len(sb.Output["output"].(string)) > 200 {
		t.Fatalf("expected truncated <=200 byte output, got %#v", sb.Output)
	}
	if sb.Output["executionMode"] != "http_fixture" || sb.Output["isolated"] != false {
		t.Fatalf("unexpected fixture execution boundary: %#v", sb.Output)
	}

	// 4. Canceled execution terminates promptly.
	cancelCtx, cancel := context.WithTimeout(ctx, 80*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := exec.Execute(cancelCtx, testWorkflow(t, "wf-sb-cancel", core.NewTask("sc", "wf-sb-cancel", "sandbox.run", "", map[string]any{
		"kind": "browser", "fixtureUrl": fixSrv.URL + "/slow", "allowedHosts": []any{fu.Host}, "allowLoopbackTest": true,
		"timeoutSeconds": 5,
	}, nil)))
	if err == nil || time.Since(start) > time.Second {
		t.Fatalf("expected fast cancellation, got err=%v elapsed=%v", err, time.Since(start))
	}
}
