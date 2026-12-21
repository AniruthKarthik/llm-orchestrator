package executor

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/agents"
	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
	"github.com/AniruthKarthik/llm-orchestrator/internal/secrets"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

type gmailClassifyFakeProvider struct{}

func (gmailClassifyFakeProvider) Name() string                       { return "gmail-clf" }
func (gmailClassifyFakeProvider) Capabilities() providers.Capabilities { return providers.Capabilities{} }
func (gmailClassifyFakeProvider) ListModels(context.Context) ([]string, error) {
	return []string{"lite-1"}, nil
}
func (gmailClassifyFakeProvider) GenerateStream(context.Context, providers.GenerateRequest) (<-chan providers.StreamChunk, error) {
	return nil, nil
}
func (gmailClassifyFakeProvider) Generate(_ context.Context, req providers.GenerateRequest) (*providers.GenerateResponse, error) {
	if strings.Contains(req.Messages[1].Content, "Invoice") {
		return &providers.GenerateResponse{Model: req.Model, Content: `{"decision":"billing","confidence":0.95}`}, nil
	}
	return &providers.GenerateResponse{Model: req.Model, Content: `{"decision":"general","confidence":0.9}`}, nil
}

func TestGmailSearchFetchClassifyDraftSendScopesAndRecovery(t *testing.T) {
	providers.Register(gmailClassifyFakeProvider{})
	defer providers.Clear()

	var draftCalls, sendCalls, failMode atomic.Int32
	const token = "gws-gmail-access-secret-789"
	bodyEnc := base64.RawURLEncoding.EncodeToString([]byte("Invoice #42 attached for approval."))
	attBytes := []byte("PDF-like invoice content")
	attEnc := base64.RawURLEncoding.EncodeToString(attBytes)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch failMode.Load() {
		case 1:
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"boom"}`))
			return
		case 2:
			_, _ = w.Write([]byte(`{"echo":"` + token + `"}`))
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/gmail/v1/users/me/threads":
			_, _ = w.Write([]byte(`{"threads":[{"id":"th-1","snippet":"Invoice #42"}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/gmail/v1/users/me/threads/th-1":
			_, _ = fmt.Fprintf(w, `{"id":"th-1","messages":[{"id":"m-1","snippet":"Invoice #42","payload":{"headers":[{"name":"From","value":"billing@vendor.test"},{"name":"To","value":"ops@company.test"},{"name":"Subject","value":"Invoice #42"}],"parts":[{"mimeType":"text/plain","body":{"data":%q}},{"filename":"invoice.txt","mimeType":"text/plain","body":{"attachmentId":"att-1"}}]}}]}`, bodyEnc)
		case r.Method == http.MethodGet && r.URL.Path == "/gmail/v1/users/me/messages/m-1/attachments/att-1":
			_, _ = fmt.Fprintf(w, `{"data":%q}`, attEnc)
		case r.Method == http.MethodPost && r.URL.Path == "/gmail/v1/users/me/drafts":
			draftCalls.Add(1)
			_, _ = w.Write([]byte(`{"id":"dr-1","message":{"id":"md-1"}}`))
		case r.Method == http.MethodPost && (r.URL.Path == "/gmail/v1/users/me/messages/send" || r.URL.Path == "/gmail/v1/users/me/drafts/send"):
			sendCalls.Add(1)
			_, _ = w.Write([]byte(`{"id":"sent-1","threadId":"th-1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	ctx := t.Context()
	s := store.NewMemoryStore()
	master := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{13}, 32))
	vault, err := secrets.NewVault(s, master)
	if err != nil {
		t.Fatal(err)
	}
	exp := time.Now().UTC().Add(time.Hour)
	seedConn := func(id, grantType, owner string, scopes []string) {
		credID := "conn-" + id
		if err := vault.PutConnectorGrant(ctx, credID, owner, "google_workspace", secrets.OAuthTokenBundle{
			AccessToken: token, ExpiresAt: exp, Scopes: scopes,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.PutConnectorGrant(ctx, store.ConnectorGrant{
			ID: id, Provider: "google_workspace", GrantType: grantType, OwnerMemberID: owner,
			AuthURL: "https://accounts.google.com/o/oauth2/v2/auth", TokenURL: "https://oauth2.googleapis.com/token",
			ClientID: "cid", CredentialID: credID, RequestedScopes: scopes, GrantedScopes: scopes,
			Status: store.ConnectorConnected, ExpiresAt: &exp,
		}); err != nil {
			t.Fatal(err)
		}
	}
	seedConn("gm-ro", store.GrantTeam, "", []string{gmailReadScope})
	seedConn("gm-compose", store.GrantTeam, "", []string{gmailComposeScope})
	seedConn("gm-send", store.GrantTeam, "", []string{gmailSendScope})
	seedConn("gm-alice", store.GrantDelegatedUser, "alice", []string{gmailReadScope})

	exec := NewExecutor(NewWorkerRegistry(), agents.NewAgentRegistry(), core.NewMemoryRegistry(), core.NewToolRegistry(), core.NewToolPolicy(), events.NewEventBus(32), s)
	exec.SetConnectorTokenResolver(vault)

	// 1. Search, fetch thread + attachment into F05 file handle, and classify with O06 decision.classify.
	srch := core.NewTask("s", "wf-gm-pipe", "gmail.search", "", map[string]any{"connectorId": "gm-ro", "query": "Invoice", "baseUrl": srv.URL}, nil)
	fetch := core.NewTask("f", "wf-gm-pipe", "gmail.fetch", "", map[string]any{"connectorId": "gm-ro", "threadId": "th-1", "saveAttachments": true, "baseUrl": srv.URL}, []string{"s"})
	clf := core.NewTask("c", "wf-gm-pipe", "decision.classify", "", map[string]any{"text": "Invoice #42"}, []string{"f"})
	clf.Provider, clf.Model = "gmail-clf", "lite-1"
	clf.Options = &core.ExecutionOptions{Decision: &core.DecisionSpec{Kind: "enum", Labels: []string{"billing", "general"}}}
	billingBranch := core.NewTask("bb", "wf-gm-pipe", "file.create", "", map[string]any{"name": "route.txt", "mediaType": "text/plain", "content": "billing"}, []string{"c"})
	billingBranch.Options = &core.ExecutionOptions{When: &core.BranchCondition{Source: core.OutputReference{TaskID: "c", Path: []string{"decision"}}, Operator: "equals", Value: "billing"}}
	if err := exec.Execute(ctx, testWorkflow(t, "wf-gm-pipe", srch, fetch, clf, billingBranch)); err != nil {
		t.Fatalf("gmail pipeline failed: %v", err)
	}
	if billingBranch.GetStatus() != core.TaskCompleted {
		t.Fatalf("expected billing branch COMPLETED, got %s", billingBranch.GetStatus())
	}
	atts, ok := fetch.GetOutput()["attachments"].([]map[string]any)
	if !ok || len(atts) != 1 {
		t.Fatalf("expected 1 saved attachment, got %+v", fetch.GetOutput())
	}
	var attHandle core.FileHandle
	rawH, _ := json.Marshal(atts[0]["handle"])
	_ = json.Unmarshal(rawH, &attHandle)
	gotAtt, err := s.ReadFile(ctx, attHandle)
	if err != nil || !bytes.Equal(gotAtt.Data, attBytes) {
		t.Fatalf("attachment mismatch: err=%v data=%q", err, gotAtt.Data)
	}

	// 2. Scope distinctions: readonly cannot draft/send; compose can draft but CANNOT send.
	if err := exec.Execute(ctx, testWorkflow(t, "wf-ro-dr", core.NewTask("d", "wf-ro-dr", "gmail.draft", "", map[string]any{
		"connectorId": "gm-ro", "to": []any{"ok@example.com"}, "subject": "Sub", "body": "Hi", "baseUrl": srv.URL,
	}, nil))); err == nil || draftCalls.Load() != 0 {
		t.Fatalf("readonly must not draft: err=%v drafts=%d", err, draftCalls.Load())
	}
	if err := exec.Execute(ctx, testWorkflow(t, "wf-comp-send", core.NewTask("sn", "wf-comp-send", "gmail.send", "", map[string]any{
		"connectorId": "gm-compose", "to": []any{"ok@example.com"}, "subject": "Sub", "body": "Hi", "baseUrl": srv.URL,
	}, nil))); err == nil || sendCalls.Load() != 0 {
		t.Fatalf("compose scope must not send: err=%v sends=%d", err, sendCalls.Load())
	}
	drTask := core.NewTask("d", "wf-comp-dr", "gmail.draft", "", map[string]any{
		"connectorId": "gm-compose", "to": []any{"ok@example.com"}, "subject": "Draft Sub", "body": "Hello", "baseUrl": srv.URL,
	}, nil)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-comp-dr", drTask)); err != nil || draftCalls.Load() != 1 {
		t.Fatalf("compose scope should draft: err=%v drafts=%d", err, draftCalls.Load())
	}

	// 3. Header injection rejected before HTTP request.
	if err := exec.Execute(ctx, testWorkflow(t, "wf-inj", core.NewTask("sn", "wf-inj", "gmail.send", "", map[string]any{
		"connectorId": "gm-send", "to": []any{"ok@example.com"}, "subject": "Bad\r\nBcc: evil@attacker.test", "body": "Hi", "baseUrl": srv.URL,
	}, nil))); err == nil || sendCalls.Load() != 0 {
		t.Fatalf("header injection must be rejected: err=%v sends=%d", err, sendCalls.Load())
	}

	// 4. Duplicate send retry with same idempotencyKey sends ONLY ONCE.
	makeSend := func() *core.Task {
		tk := core.NewTask("sn", "wf-gm-send", "gmail.send", "", map[string]any{
			"connectorId": "gm-send", "to": []any{"approved@example.com"}, "subject": "Approved Report", "body": "Report v1", "baseUrl": srv.URL,
		}, nil)
		tk.Options = &core.ExecutionOptions{Action: &core.ActionPolicy{Category: "message", IdempotencyKey: "mail-report-v1"}}
		return tk
	}
	for _, runID := range []string{"run-gm-1", "run-gm-2"} {
		wf := testWorkflow(t, "wf-gm-send", makeSend())
		res, err := exec.Reserve(ctx, wf.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := res.PrepareRun(ctx, runID, wf); err != nil {
			res.Release()
			t.Fatal(err)
		}
		if err := res.Execute(wf); err != nil {
			res.Release()
			t.Fatalf("%s failed: %v", runID, err)
		}
		res.Release()
	}
	if sendCalls.Load() != 1 {
		t.Fatalf("expected exactly 1 HTTP send across duplicate retries, got %d", sendCalls.Load())
	}

	// 5. Delegated-user isolation.
	if err := exec.Execute(WithActor(ctx, "bob"), testWorkflow(t, "wf-gm-bob", core.NewTask("s", "wf-gm-bob", "gmail.search", "", map[string]any{
		"connectorId": "gm-alice", "baseUrl": srv.URL,
	}, nil))); err == nil {
		t.Fatal("bob must not access alice delegated gmail grant")
	}

	// 6. Ambiguous HTTP 500 on gmail.send -> UNCERTAIN; secret echo sanitized.
	failMode.Store(1)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-gm-500", core.NewTask("sn", "wf-gm-500", "gmail.send", "", map[string]any{
		"connectorId": "gm-send", "to": []any{"approved@example.com"}, "subject": "Retry Test", "body": "Hi", "baseUrl": srv.URL,
	}, nil))); !errors.Is(err, store.ErrEffectUncertain) && !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatalf("expected UNCERTAIN on HTTP 500 send, got %v", err)
	}
	failMode.Store(2)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-gm-echo", core.NewTask("sn", "wf-gm-echo", "gmail.send", "", map[string]any{
		"connectorId": "gm-send", "to": []any{"approved@example.com"}, "subject": "Echo Test", "body": "Hi", "baseUrl": srv.URL,
	}, nil))); err == nil || strings.Contains(err.Error(), token) {
		t.Fatalf("expected sanitized secret-echo error, got %v", err)
	}

	// 7. Approval parameter binding: mutating recipient after approval invalidates approval.
	d1, err := exec.describeAction(ctx, nil, testWorkflow(t, "wf-bind", core.NewTask("sn", "wf-bind", "gmail.send", "", map[string]any{
		"connectorId": "gm-send", "to": []any{"alice@example.com"}, "subject": "Pay", "body": "Amount 100", "baseUrl": srv.URL,
	}, nil)), core.NewTask("sn", "wf-bind", "gmail.send", "", map[string]any{
		"connectorId": "gm-send", "to": []any{"alice@example.com"}, "subject": "Pay", "body": "Amount 100", "baseUrl": srv.URL,
	}, nil), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	d2, err := exec.describeAction(ctx, nil, testWorkflow(t, "wf-bind", core.NewTask("sn", "wf-bind", "gmail.send", "", map[string]any{
		"connectorId": "gm-send", "to": []any{"eve@attacker.test"}, "subject": "Pay", "body": "Amount 100", "baseUrl": srv.URL,
	}, nil)), core.NewTask("sn", "wf-bind", "gmail.send", "", map[string]any{
		"connectorId": "gm-send", "to": []any{"eve@attacker.test"}, "subject": "Pay", "body": "Amount 100", "baseUrl": srv.URL,
	}, nil), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if d1.ParamDigest == d2.ParamDigest || d1.Destination == d2.Destination {
		t.Fatalf("changing recipient must change ParamDigest and Destination: d1=%+v d2=%+v", d1, d2)
	}
}

