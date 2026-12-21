package executor

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/agents"
	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/secrets"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func TestSlackPostNotifyScopesAllowlistAndErrors(t *testing.T) {
	var postCalls, mode atomic.Int32
	var lastPayload atomic.Value
	const token = "xoxb-slack-secret-token-999"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		postCalls.Add(1)
		b, _ := io.ReadAll(r.Body)
		lastPayload.Store(string(b))
		w.Header().Set("Content-Type", "application/json")
		switch mode.Load() {
		case 1:
			_, _ = w.Write([]byte(`{"ok":false,"error":"missing_scope"}`))
		case 2:
			_, _ = w.Write([]byte(`{"ok":false,"error":"ratelimited"}`))
		case 3:
			_, _ = w.Write([]byte(`{"ok":true,"ts":"1.2","echo":"` + token + `"}`))
		default:
			_, _ = w.Write([]byte(`{"ok":true,"channel":"C-OPS","ts":"1700000000.0001"}`))
		}
	}))
	defer srv.Close()

	ctx := t.Context()
	s := store.NewMemoryStore()
	master := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{23}, 32))
	vault, err := secrets.NewVault(s, master)
	if err != nil {
		t.Fatal(err)
	}
	exp := time.Now().UTC().Add(time.Hour)
	seed := func(id string, scopes []string) {
		if err := vault.PutConnectorGrant(ctx, "conn-"+id, "", "slack", secrets.OAuthTokenBundle{
			AccessToken: token, ExpiresAt: exp, Scopes: scopes,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.PutConnectorGrant(ctx, store.ConnectorGrant{
			ID: id, Provider: "slack", GrantType: store.GrantTeam,
			AuthURL: "https://slack.com/oauth/v2/authorize", TokenURL: "https://slack.com/api/oauth.v2.access",
			ClientID: "cid", CredentialID: "conn-" + id, RequestedScopes: scopes, GrantedScopes: scopes,
			Status: store.ConnectorConnected, ExpiresAt: &exp,
		}); err != nil {
			t.Fatal(err)
		}
	}
	seed("sl-ro", []string{"channels:read"})
	seed("sl-rw", []string{slackWriteScope})

	exec := NewExecutor(NewWorkerRegistry(), agents.NewAgentRegistry(), core.NewMemoryRegistry(), core.NewToolRegistry(), core.NewToolPolicy(), events.NewEventBus(32), s)
	exec.SetConnectorTokenResolver(vault)

	// 1. Missing chat:write scope and unpermitted channel rejected before HTTP POST.
	if err := exec.Execute(ctx, testWorkflow(t, "wf-ro", core.NewTask("p", "wf-ro", "slack.post", "", map[string]any{
		"connectorId": "sl-ro", "channel": "C-OPS", "text": "hi", "baseUrl": srv.URL,
	}, nil))); err == nil || postCalls.Load() != 0 {
		t.Fatalf("missing scope must block slack.post: err=%v calls=%d", err, postCalls.Load())
	}
	if err := exec.Execute(ctx, testWorkflow(t, "wf-ch", core.NewTask("p", "wf-ch", "slack.post", "", map[string]any{
		"connectorId": "sl-rw", "channel": "C-SECRET", "allowedChannels": []any{"C-OPS"}, "text": "hi", "baseUrl": srv.URL,
	}, nil))); err == nil || postCalls.Load() != 0 {
		t.Fatalf("unpermitted channel must block slack.post: err=%v calls=%d", err, postCalls.Load())
	}

	// 2. Threaded post with duplicate retry deduplication via action_effects.
	makePost := func() *core.Task {
		tk := core.NewTask("p", "wf-sl", "slack.post", "", map[string]any{
			"connectorId": "sl-rw", "channel": "C-OPS", "allowedChannels": []any{"C-OPS"}, "threadTs": "16999.1", "text": "Weekly report ready", "baseUrl": srv.URL,
		}, nil)
		tk.Options = &core.ExecutionOptions{Action: &core.ActionPolicy{Category: "message", IdempotencyKey: "sl-rep-1"}}
		return tk
	}
	for _, rid := range []string{"run-s1", "run-s2"} {
		wf := testWorkflow(t, "wf-sl", makePost())
		res, err := exec.Reserve(ctx, wf.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := res.PrepareRun(ctx, rid, wf); err != nil {
			res.Release()
			t.Fatal(err)
		}
		if err := res.Execute(wf); err != nil {
			res.Release()
			t.Fatalf("%s failed: %v", rid, err)
		}
		res.Release()
	}
	if postCalls.Load() != 1 || !strings.Contains(lastPayload.Load().(string), `"thread_ts":"16999.1"`) {
		t.Fatalf("expected 1 threaded slack post, got calls=%d payload=%v", postCalls.Load(), lastPayload.Load())
	}

	// 3. Approval notification reads approval record and redacts preview without leaking tokens.
	wfA := testWorkflow(t, "wf-app", core.NewTask("t", "wf-app", "noop", "", nil, nil))
	resA, _ := exec.Reserve(ctx, wfA.ID)
	if _, err := resA.PrepareRun(ctx, "run-app-1", wfA); err != nil {
		t.Fatal(err)
	}
	wfA.RunID = "run-app-1"
	if err := s.StartRun(ctx, store.WorkflowToRecord(wfA), []store.TaskRecord{{RunID: "run-app-1", WorkflowID: "wf-app", ID: "t", Name: "Send", Status: "PENDING"}}); err != nil {
		t.Fatal(err)
	}
	defer resA.Release()
	if err := s.SaveApproval(ctx, store.ApprovalRecord{
		ID: "apr-1", RunID: "run-app-1", WorkflowID: "wf-app", TaskID: "t", TaskName: "Send",
		Status: store.ApprovalPending, Operation: "gmail.send", Destination: "gmail:lead@co.test",
		Scope: "workspace:default:gmail:send", Preview: "Bearer leaked-secret-value", CreatedAt: time.Now().UTC(),
	}, store.TaskRecord{RunID: "run-app-1", WorkflowID: "wf-app", ID: "t", Name: "Send", Status: "PENDING"}); err != nil {
		t.Fatal(err)
	}
	notify := core.NewTask("n", "wf-notif", "slack.notify_approval", "", map[string]any{
		"connectorId": "sl-rw", "channel": "C-OPS", "approvalId": "apr-1", "baseUrl": srv.URL,
	}, nil)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-notif", notify)); err != nil {
		t.Fatalf("slack.notify_approval failed: %v", err)
	}
	var sent map[string]any
	_ = json.Unmarshal([]byte(lastPayload.Load().(string)), &sent)
	if !strings.Contains(sent["text"].(string), "apr-1") || strings.Contains(sent["text"].(string), "leaked-secret-value") {
		t.Fatalf("bad approval notification text: %v", sent["text"])
	}

	// 4. Slack HTTP 200 ok:false errors & secret echo.
	mode.Store(1)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-ms", core.NewTask("p", "wf-ms", "slack.post", "", map[string]any{
		"connectorId": "sl-rw", "channel": "C-OPS", "text": "x", "baseUrl": srv.URL,
	}, nil))); !errors.Is(err, ErrNotApplied) {
		t.Fatalf("expected ErrNotApplied on missing_scope, got %v", err)
	}
	mode.Store(2)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-rl", core.NewTask("p", "wf-rl", "slack.post", "", map[string]any{
		"connectorId": "sl-rw", "channel": "C-OPS", "text": "x", "baseUrl": srv.URL,
	}, nil))); !errors.Is(err, store.ErrEffectUncertain) && !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatalf("expected UNCERTAIN on ratelimited, got %v", err)
	}
	mode.Store(3)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-ec", core.NewTask("p", "wf-ec", "slack.post", "", map[string]any{
		"connectorId": "sl-rw", "channel": "C-OPS", "text": "x", "baseUrl": srv.URL,
	}, nil))); err == nil || strings.Contains(err.Error(), token) {
		t.Fatalf("expected sanitized secret-echo error, got %v", err)
	}
}
