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
	"unicode/utf8"

	"github.com/AniruthKarthik/llm-orchestrator/internal/agents"
	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/secrets"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func TestDiscordPostNotifyScopesAllowlistAndErrors(t *testing.T) {
	var postCalls, mode atomic.Int32
	var lastPayload, lastPath atomic.Value
	const token = "discord-bot-secret-token-777"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bot "+token {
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
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"Missing Permissions"}`))
		case 2:
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"message":"rate limited","retry_after":1.5}`))
		case 3:
			_, _ = w.Write([]byte(`{"id":"m-9","channel_id":"123","echo":"` + token + `"}`))
		default:
			_, _ = w.Write([]byte(`{"id":"9990001","channel_id":"123456"}`))
		}
	}))
	defer srv.Close()

	ctx := t.Context()
	s := store.NewMemoryStore()
	master := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{31}, 32))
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
		if err := vault.PutConnectorGrant(ctx, "conn-"+id, owner, "discord", secrets.OAuthTokenBundle{
			AccessToken: token, ExpiresAt: exp, Scopes: scopes,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.PutConnectorGrant(ctx, store.ConnectorGrant{
			ID: id, Provider: "discord", GrantType: grantType, OwnerMemberID: owner,
			AuthURL: "https://discord.com/oauth2/authorize", TokenURL: "https://discord.com/api/oauth2/token",
			ClientID: "cid", CredentialID: "conn-" + id, RequestedScopes: scopes, GrantedScopes: scopes,
			Status: store.ConnectorConnected, ExpiresAt: &exp,
		}); err != nil {
			t.Fatal(err)
		}
	}
	seed("dc-ro", "", []string{"identify", "guilds"})
	seed("dc-bot", "", []string{discordBotScope})
	seed("dc-alice", "alice", []string{discordBotScope})

	exec := NewExecutor(NewWorkerRegistry(), agents.NewAgentRegistry(), core.NewMemoryRegistry(), core.NewToolRegistry(), core.NewToolPolicy(), events.NewEventBus(32), s)
	exec.SetConnectorTokenResolver(vault)

	// 1. Missing bot scope, unpermitted guild/channel, bad ID, >2000 runes, and non-loopback baseUrl rejected pre-HTTP.
	badCases := []struct {
		name  string
		input map[string]any
	}{
		{"missing bot scope", map[string]any{"connectorId": "dc-ro", "channelId": "123456", "content": "hi", "baseUrl": srv.URL}},
		{"bad channel allowlist", map[string]any{"connectorId": "dc-bot", "channelId": "999999", "allowedChannels": []any{"123456"}, "content": "hi", "baseUrl": srv.URL}},
		{"bad guild allowlist", map[string]any{"connectorId": "dc-bot", "guildId": "G-EVIL", "allowedGuilds": []any{"G-OK"}, "channelId": "123456", "content": "hi", "baseUrl": srv.URL}},
		{"path traversal id", map[string]any{"connectorId": "dc-bot", "channelId": "123/../../x", "content": "hi", "baseUrl": srv.URL}},
		{"over 2000 runes", map[string]any{"connectorId": "dc-bot", "channelId": "123456", "content": strings.Repeat("a", maxDiscordContentRunes+1), "baseUrl": srv.URL}},
		{"non-loopback baseUrl", map[string]any{"connectorId": "dc-bot", "channelId": "123456", "content": "hi", "baseUrl": "https://evil.example"}},
	}
	for _, tc := range badCases {
		if err := exec.Execute(ctx, testWorkflow(t, "wf-bad", core.NewTask("p", "wf-bad", "discord.post", "", tc.input, nil))); err == nil {
			t.Fatalf("%s: expected error", tc.name)
		}
	}
	if postCalls.Load() != 0 {
		t.Fatalf("expected 0 HTTP calls for invalid/unauthorized requests, got %d", postCalls.Load())
	}

	// 2. Delegated-user grant cannot be used by another caller.
	if err := exec.Execute(WithActor(ctx, "bob"), testWorkflow(t, "wf-del", core.NewTask("p", "wf-del", "discord.post", "", map[string]any{
		"connectorId": "dc-alice", "channelId": "123456", "content": "hi", "baseUrl": srv.URL,
	}, nil))); err == nil || postCalls.Load() != 0 {
		t.Fatalf("delegated grant must reject other member: err=%v calls=%d", err, postCalls.Load())
	}

	// 3. Permitted reply post disables mass mentions and deduplicates retries via action_effects.
	makePost := func() *core.Task {
		tk := core.NewTask("p", "wf-dc", "discord.post", "", map[string]any{
			"connectorId": "dc-bot", "guildId": "G-OK", "allowedGuilds": []any{"G-OK"},
			"channelId": "123456", "allowedChannels": []any{"123456"},
			"replyToMessageId": "8880001", "content": "Report ready @everyone", "baseUrl": srv.URL,
		}, nil)
		tk.Options = &core.ExecutionOptions{Action: &core.ActionPolicy{Category: "message", IdempotencyKey: "dc-rep-1"}}
		return tk
	}
	for _, rid := range []string{"run-d1", "run-d2"} {
		wf := testWorkflow(t, "wf-dc", makePost())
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
	if postCalls.Load() != 1 {
		t.Fatalf("expected 1 deduplicated discord post, got %d", postCalls.Load())
	}
	if lastPath.Load().(string) != "/api/v10/channels/123456/messages" {
		t.Fatalf("unexpected path: %v", lastPath.Load())
	}
	var sent map[string]any
	if err := json.Unmarshal([]byte(lastPayload.Load().(string)), &sent); err != nil {
		t.Fatal(err)
	}
	ref, _ := sent["message_reference"].(map[string]any)
	am, _ := sent["allowed_mentions"].(map[string]any)
	parse, _ := am["parse"].([]any)
	if ref["message_id"] != "8880001" || am == nil || len(parse) != 0 {
		t.Fatalf("expected message_reference and empty allowed_mentions.parse, got %s", lastPayload.Load())
	}

	// 4. Approval notification redacts secrets and truncates long previews to 2000 runes.
	wfA := testWorkflow(t, "wf-dc-app", core.NewTask("t", "wf-dc-app", "noop", "", nil, nil))
	resA, _ := exec.Reserve(ctx, wfA.ID)
	if _, err := resA.PrepareRun(ctx, "run-dc-app-1", wfA); err != nil {
		t.Fatal(err)
	}
	wfA.RunID = "run-dc-app-1"
	if err := s.StartRun(ctx, store.WorkflowToRecord(wfA), []store.TaskRecord{{RunID: "run-dc-app-1", WorkflowID: "wf-dc-app", ID: "t", Name: "Send", Status: "PENDING"}}); err != nil {
		t.Fatal(err)
	}
	defer resA.Release()
	longPreview := "Bearer leaked-discord-secret " + strings.Repeat("x", 2500)
	if err := s.SaveApproval(ctx, store.ApprovalRecord{
		ID: "apr-dc-1", RunID: "run-dc-app-1", WorkflowID: "wf-dc-app", TaskID: "t", TaskName: "Send",
		Status: store.ApprovalPending, Operation: "gmail.send", Destination: "gmail:lead@co.test",
		Scope: "workspace:default:gmail:send", Preview: longPreview, CreatedAt: time.Now().UTC(),
	}, store.TaskRecord{RunID: "run-dc-app-1", WorkflowID: "wf-dc-app", ID: "t", Name: "Send", Status: "PENDING"}); err != nil {
		t.Fatal(err)
	}
	if err := exec.Execute(ctx, testWorkflow(t, "wf-dc-notif", core.NewTask("n", "wf-dc-notif", "discord.notify_approval", "", map[string]any{
		"connectorId": "dc-bot", "guildId": "G-OK", "channelId": "123456", "approvalId": "apr-dc-1", "baseUrl": srv.URL,
	}, nil))); err != nil {
		t.Fatalf("discord.notify_approval failed: %v", err)
	}
	_ = json.Unmarshal([]byte(lastPayload.Load().(string)), &sent)
	txt, _ := sent["content"].(string)
	if !strings.Contains(txt, "apr-dc-1") || strings.Contains(txt, "leaked-discord-secret") || utf8.RuneCountInString(txt) > maxDiscordContentRunes {
		t.Fatalf("bad approval notification text (len=%d): %q", utf8.RuneCountInString(txt), txt[:min(len(txt), 160)])
	}

	// 5. 403 -> ErrNotApplied, 429 -> UNCERTAIN, secret echo -> UNCERTAIN without leaking token.
	mode.Store(1)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-dc-403", core.NewTask("p", "wf-dc-403", "discord.post", "", map[string]any{
		"connectorId": "dc-bot", "channelId": "123456", "content": "x", "baseUrl": srv.URL,
	}, nil))); !errors.Is(err, ErrNotApplied) {
		t.Fatalf("expected ErrNotApplied on 403, got %v", err)
	}
	mode.Store(2)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-dc-429", core.NewTask("p", "wf-dc-429", "discord.post", "", map[string]any{
		"connectorId": "dc-bot", "channelId": "123456", "content": "x", "baseUrl": srv.URL,
	}, nil))); !errors.Is(err, store.ErrEffectUncertain) && !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatalf("expected UNCERTAIN on 429, got %v", err)
	}
	mode.Store(3)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-dc-ec", core.NewTask("p", "wf-dc-ec", "discord.post", "", map[string]any{
		"connectorId": "dc-bot", "channelId": "123456", "content": "x", "baseUrl": srv.URL,
	}, nil))); err == nil || strings.Contains(err.Error(), token) {
		t.Fatalf("expected sanitized secret-echo error, got %v", err)
	}
}
