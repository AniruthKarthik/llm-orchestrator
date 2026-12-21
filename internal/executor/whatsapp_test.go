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

func TestWhatsAppTextTemplateRestrictionsAndGovernance(t *testing.T) {
	var postCalls, mode atomic.Int32
	var lastPayload, lastPath atomic.Value
	const token = "wa-cloud-secret-token-888"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		postCalls.Add(1)
		lastPath.Store(r.URL.Path)
		b, _ := io.ReadAll(r.Body)
		lastPayload.Store(string(b))
		w.Header().Set("Content-Type", "application/json")
		switch mode.Load() {
		case 1:
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"code":131047,"message":"Re-engagement message"}}`))
		case 2:
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"code":131026,"message":"Message undeliverable"}}`))
		case 3:
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"code":132001,"message":"Template name does not exist"}}`))
		case 4:
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"code":130429,"message":"Throughput hit"}}`))
		case 5:
			_, _ = w.Write([]byte(`{"messages":[{"id":"wamid.echo"}],"echo":"` + token + `"}`))
		default:
			_, _ = w.Write([]byte(`{"messages":[{"id":"wamid.12345","message_status":"accepted"}]}`))
		}
	}))
	defer srv.Close()

	ctx := t.Context()
	s := store.NewMemoryStore()
	master := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{41}, 32))
	vault, err := secrets.NewVault(s, master)
	if err != nil {
		t.Fatal(err)
	}
	exp := time.Now().UTC().Add(time.Hour)
	seed := func(id, owner string, scopes []string) {
		grantType := store.GrantTeam
		if owner != "" {
			grantType = store.GrantDelegatedUser
		}
		if err := vault.PutConnectorGrant(ctx, "conn-"+id, owner, "whatsapp", secrets.OAuthTokenBundle{
			AccessToken: token, ExpiresAt: exp, Scopes: scopes,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.PutConnectorGrant(ctx, store.ConnectorGrant{
			ID: id, Provider: "whatsapp", GrantType: grantType, OwnerMemberID: owner,
			AuthURL: "https://www.facebook.com/v21.0/dialog/oauth", TokenURL: "https://graph.facebook.com/v21.0/oauth/access_token",
			ClientID: "cid", CredentialID: "conn-" + id, RequestedScopes: scopes, GrantedScopes: scopes,
			Status: store.ConnectorConnected, ExpiresAt: &exp,
		}); err != nil {
			t.Fatal(err)
		}
	}
	seed("wa-ro", "", []string{"whatsapp_business_management"})
	seed("wa-rw", "", []string{whatsAppScope})
	seed("wa-alice", "alice", []string{whatsAppScope})

	exec := NewExecutor(NewWorkerRegistry(), agents.NewAgentRegistry(), core.NewMemoryRegistry(), core.NewToolRegistry(), core.NewToolPolicy(), events.NewEventBus(32), s)
	exec.SetConnectorTokenResolver(vault)

	staleInbound := time.Now().UTC().Add(-25 * time.Hour).Format(time.RFC3339)
	freshInbound := time.Now().UTC().Add(-1 * time.Hour).Format(time.RFC3339)

	// 1. Pre-HTTP validation & restriction checks.
	badCases := []struct {
		name  string
		op    string
		input map[string]any
	}{
		{"missing scope", "whatsapp.send_text", map[string]any{"connectorId": "wa-ro", "phoneNumberId": "1001001", "to": "+15551234567", "body": "hi", "baseUrl": srv.URL}},
		{"bad phone", "whatsapp.send_text", map[string]any{"connectorId": "wa-rw", "phoneNumberId": "1001001", "to": "not-a-phone", "body": "hi", "baseUrl": srv.URL}},
		{"disallowed recipient", "whatsapp.send_text", map[string]any{"connectorId": "wa-rw", "phoneNumberId": "1001001", "to": "+15559999999", "allowedRecipients": []any{"+15551234567"}, "body": "hi", "baseUrl": srv.URL}},
		{"disallowed pnid", "whatsapp.send_text", map[string]any{"connectorId": "wa-rw", "phoneNumberId": "9999999", "allowedPhoneNumberIds": []any{"1001001"}, "to": "+15551234567", "body": "hi", "baseUrl": srv.URL}},
		{"expired 24h window", "whatsapp.send_text", map[string]any{"connectorId": "wa-rw", "phoneNumberId": "1001001", "to": "+15551234567", "body": "hi", "lastInboundAt": staleInbound, "baseUrl": srv.URL}},
		{"missing session timestamp", "whatsapp.send_text", map[string]any{"connectorId": "wa-rw", "phoneNumberId": "1001001", "to": "+15551234567", "body": "hi", "requireSessionWindow": true, "baseUrl": srv.URL}},
		{"bad template name", "whatsapp.send_template", map[string]any{"connectorId": "wa-rw", "phoneNumberId": "1001001", "to": "+15551234567", "templateName": "Bad-Name!", "baseUrl": srv.URL}},
		{"disallowed template", "whatsapp.send_template", map[string]any{"connectorId": "wa-rw", "phoneNumberId": "1001001", "to": "+15551234567", "templateName": "other_tpl", "allowedTemplates": []any{"approval_alert"}, "baseUrl": srv.URL}},
		{"over 4096 runes", "whatsapp.send_text", map[string]any{"connectorId": "wa-rw", "phoneNumberId": "1001001", "to": "+15551234567", "body": strings.Repeat("a", maxWhatsAppTextRunes+1), "baseUrl": srv.URL}},
		{"non-loopback baseUrl", "whatsapp.send_text", map[string]any{"connectorId": "wa-rw", "phoneNumberId": "1001001", "to": "+15551234567", "body": "hi", "baseUrl": "https://evil.example"}},
	}
	for _, tc := range badCases {
		if err := exec.Execute(ctx, testWorkflow(t, "wf-wa-bad", core.NewTask("p", "wf-wa-bad", tc.op, "", tc.input, nil))); err == nil {
			t.Fatalf("%s: expected error", tc.name)
		}
	}
	if err := exec.Execute(WithActor(ctx, "bob"), testWorkflow(t, "wf-wa-del", core.NewTask("p", "wf-wa-del", "whatsapp.send_text", "", map[string]any{
		"connectorId": "wa-alice", "phoneNumberId": "1001001", "to": "+15551234567", "body": "hi", "baseUrl": srv.URL,
	}, nil))); err == nil {
		t.Fatal("delegated grant must block other caller")
	}
	if postCalls.Load() != 0 {
		t.Fatalf("expected 0 HTTP calls for blocked sends, got %d", postCalls.Load())
	}

	// 2. Permitted text reply inside 24h window with idempotent retry deduplication.
	makeReply := func() *core.Task {
		tk := core.NewTask("p", "wf-wa-rep", "whatsapp.send_text", "", map[string]any{
			"connectorId": "wa-rw", "phoneNumberId": "1001001", "to": "+15551234567",
			"allowedRecipients": []any{"15551234567"}, "replyToMessageId": "wamid.in1",
			"lastInboundAt": freshInbound, "requireSessionWindow": true,
			"body": "Status ok Bearer secret-val", "baseUrl": srv.URL,
		}, nil)
		tk.Options = &core.ExecutionOptions{Action: &core.ActionPolicy{Category: "message", IdempotencyKey: "wa-idem-1"}}
		return tk
	}
	for _, rid := range []string{"run-wa-1", "run-wa-2"} {
		wf := testWorkflow(t, "wf-wa-rep", makeReply())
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
	if postCalls.Load() != 1 || lastPath.Load().(string) != "/v21.0/1001001/messages" {
		t.Fatalf("expected 1 deduplicated send, got calls=%d path=%v", postCalls.Load(), lastPath.Load())
	}
	var sent map[string]any
	_ = json.Unmarshal([]byte(lastPayload.Load().(string)), &sent)
	txt, _ := sent["text"].(map[string]any)
	cxt, _ := sent["context"].(map[string]any)
	if sent["to"] != "15551234567" || cxt["message_id"] != "wamid.in1" || strings.Contains(txt["body"].(string), "secret-val") {
		t.Fatalf("unexpected text payload: %s", lastPayload.Load())
	}

	// 3. Permitted template send outside 24h window.
	if err := exec.Execute(ctx, testWorkflow(t, "wf-wa-tpl", core.NewTask("t", "wf-wa-tpl", "whatsapp.send_template", "", map[string]any{
		"connectorId": "wa-rw", "phoneNumberId": "1001001", "to": "15551234567",
		"templateName": "approval_alert", "allowedTemplates": []any{"approval_alert"},
		"languageCode": "en_US", "bodyParams": []any{"apr-42", "gmail.send"}, "baseUrl": srv.URL,
	}, nil))); err != nil {
		t.Fatalf("whatsapp.send_template failed: %v", err)
	}
	_ = json.Unmarshal([]byte(lastPayload.Load().(string)), &sent)
	if sent["type"] != "template" {
		t.Fatalf("expected template payload, got %s", lastPayload.Load())
	}

	// 4. Meta error classifications & secret-echo sanitization.
	for _, tc := range []struct {
		mode      int32
		substr    string
		uncertain bool
	}{
		{1, "131047", false},
		{2, "131026", false},
		{3, "132001", false},
		{4, "130429", true},
	} {
		mode.Store(tc.mode)
		err := exec.Execute(ctx, testWorkflow(t, "wf-wa-err", core.NewTask("p", "wf-wa-err", "whatsapp.send_text", "", map[string]any{
			"connectorId": "wa-rw", "phoneNumberId": "1001001", "to": "15551234567", "body": "x", "baseUrl": srv.URL,
		}, nil)))
		if err == nil || !strings.Contains(err.Error(), tc.substr) {
			t.Fatalf("mode %d: expected %q in error, got %v", tc.mode, tc.substr, err)
		}
		isUnc := errors.Is(err, store.ErrEffectUncertain) || errors.Is(err, ErrOutcomeUncertain)
		if isUnc != tc.uncertain {
			t.Fatalf("mode %d: uncertain=%v want %v (%v)", tc.mode, isUnc, tc.uncertain, err)
		}
	}
	mode.Store(5)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-wa-ec", core.NewTask("p", "wf-wa-ec", "whatsapp.send_text", "", map[string]any{
		"connectorId": "wa-rw", "phoneNumberId": "1001001", "to": "15551234567", "body": "x", "baseUrl": srv.URL,
	}, nil))); err == nil || strings.Contains(err.Error(), token) {
		t.Fatalf("expected sanitized secret-echo error, got %v", err)
	}
}

