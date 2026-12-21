package api

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func signDiscord(priv ed25519.PrivateKey, ts, body string) string {
	msg := append([]byte(ts), body...)
	return hex.EncodeToString(ed25519.Sign(priv, msg))
}

func TestDiscordSignedInteractionsRBACGuildChannelAndDedup(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)

	server, _ := testServer(t)
	server.apiKey = "owner-key"
	if err := server.EnableVault(testVaultKey(t)); err != nil {
		t.Fatal(err)
	}
	h := server.Routes()

	call := func(key, method, path, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "http://example.test"+path, strings.NewReader(body))
		r.Header.Set("Origin", "http://example.test")
		if key != "" {
			r.Header.Set("Authorization", "Bearer "+key)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s got %d want %d: %s", method, path, w.Code, want, w.Body)
		}
		return w
	}
	sendDiscord := func(ts, sig, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest("POST", "http://example.test/api/v1/channels/discord/interactions", strings.NewReader(body))
		r.Header.Set("X-Signature-Timestamp", ts)
		r.Header.Set("X-Signature-Ed25519", sig)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("discord interaction got %d want %d: %s", w.Code, want, w.Body)
		}
		return w
	}

	exp := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	call("owner-key", "PUT", "/api/v1/credentials/discord-public-key", fmt.Sprintf(`{"scope":{"agentId":"connector:discord","provider":"discord","action":"connector.client"},"secret":%q,"expiresAt":%q}`, pubHex, exp), 204)

	call("owner-key", "POST", "/api/v1/members", `{"id":"rd-dc","role":"reader","kind":"user"}`, 201)
	call("owner-key", "POST", "/api/v1/members", `{"id":"ap-dc","role":"approver","kind":"user"}`, 201)

	// Scope approver strictly to guild G-OPS and channel C-OPS.
	call("owner-key", "PUT", "/api/v1/channels/identities/discord/D-READ", `{"memberId":"rd-dc","allowedChannels":["guild:G-OPS","C-OPS"],"enabled":true}`, 200)
	call("owner-key", "PUT", "/api/v1/channels/identities/discord/D-APP", `{"memberId":"ap-dc","allowedChannels":["guild:G-OPS","C-OPS"],"enabled":true}`, 200)

	nowTS := strconv.FormatInt(time.Now().Unix(), 10)
	staleTS := strconv.FormatInt(time.Now().Add(-10*time.Minute).Unix(), 10)

	// 1. Ed25519 signature, malformed hex, and timestamp replay protection before PING pong.
	ping := `{"id":"int-ping","type":1}`
	sendDiscord(nowTS, "deadbeef", ping, 401)
	sendDiscord(staleTS, signDiscord(priv, staleTS, ping), ping, 401)
	_, otherPriv, _ := ed25519.GenerateKey(rand.Reader)
	sendDiscord(nowTS, signDiscord(otherPriv, nowTS, ping), ping, 401)
	pong := sendDiscord(nowTS, signDiscord(priv, nowTS, ping), ping, 200)
	if !strings.Contains(pong.Body.String(), `"type":1`) {
		t.Fatalf("expected PONG type:1, got %s", pong.Body)
	}

	// Start a workflow awaiting approval.
	call("owner-key", "POST", "/api/v1/workflows", `{"id":"wf-dc-ap","name":"Discord Gate","tasks":[{"id":"t1","name":"file.create","requiresApproval":true,"input":{"name":"d.txt","mediaType":"text/plain","content":"hi"}}]}`, 201)
	call("owner-key", "POST", "/api/v1/workflows/wf-dc-ap/execute", "", 202)
	var pending []store.ApprovalRecord
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		res := call("owner-key", "GET", "/api/v1/approvals?status=PENDING", "", 200)
		_ = json.Unmarshal(res.Body.Bytes(), &pending)
		if len(pending) > 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if len(pending) != 1 {
		t.Fatal("expected pending approval")
	}

	// 2. Unsupported event types/commands rejected with 400.
	for name, body := range map[string]string{
		"unsupported type": `{"id":"ev-t","type":5,"guild_id":"G-OPS","channel_id":"C-OPS","member":{"user":{"id":"D-APP"}}}`,
		"unknown command":  `{"id":"ev-c","type":2,"guild_id":"G-OPS","channel_id":"C-OPS","member":{"user":{"id":"D-APP"}},"data":{"name":"nuke"}}`,
		"bad custom_id":    `{"id":"ev-b","type":3,"guild_id":"G-OPS","channel_id":"C-OPS","member":{"user":{"id":"D-APP"}},"data":{"custom_id":"oops"}}`,
	} {
		sendDiscord(nowTS, signDiscord(priv, nowTS, body), body, 400)
		_ = name
	}

	// 3. Unmapped user, wrong guild, DM when guild-scoped, wrong channel, and reader role rejected with 403.
	btn := fmt.Sprintf("approve:wf-dc-ap:t1:%s", pending[0].ID)
	for name, body := range map[string]string{
		"unmapped":     fmt.Sprintf(`{"id":"ev-u","type":3,"guild_id":"G-OPS","channel_id":"C-OPS","member":{"user":{"id":"D-NOPE"}},"data":{"custom_id":%q}}`, btn),
		"wrong guild":  fmt.Sprintf(`{"id":"ev-g","type":3,"guild_id":"G-OTHER","channel_id":"C-OPS","member":{"user":{"id":"D-APP"}},"data":{"custom_id":%q}}`, btn),
		"dm missing g": fmt.Sprintf(`{"id":"ev-dm","type":3,"channel_id":"C-OPS","user":{"id":"D-APP"},"data":{"custom_id":%q}}`, btn),
		"wrong chan":   fmt.Sprintf(`{"id":"ev-ch","type":3,"guild_id":"G-OPS","channel_id":"C-BAD","member":{"user":{"id":"D-APP"}},"data":{"custom_id":%q}}`, btn),
		"low role":     fmt.Sprintf(`{"id":"ev-r","type":3,"guild_id":"G-OPS","channel_id":"C-OPS","member":{"user":{"id":"D-READ"}},"data":{"custom_id":%q}}`, btn),
	} {
		res := sendDiscord(nowTS, signDiscord(priv, nowTS, body), body, 403)
		_ = name
		_ = res
	}

	// 4. Permitted component approval attributable to ap-dc, plus duplicate interaction dedup.
	okBody := fmt.Sprintf(`{"id":"ev-ok-1","type":3,"guild_id":"G-OPS","channel_id":"C-OPS","member":{"user":{"id":"D-APP"}},"data":{"custom_id":%q}}`, btn)
	okRes := sendDiscord(nowTS, signDiscord(priv, nowTS, okBody), okBody, 200)
	if !strings.Contains(okRes.Body.String(), `"flags":64`) || !strings.Contains(okRes.Body.String(), "approved by ap-dc") {
		t.Fatalf("unexpected discord approval response: %s", okRes.Body)
	}
	dupRes := sendDiscord(nowTS, signDiscord(priv, nowTS, okBody), okBody, 200)
	if !strings.Contains(dupRes.Body.String(), "Duplicate interaction ignored") {
		t.Fatalf("expected duplicate ack, got %s", dupRes.Body)
	}

	// 5. Slash command status works for mapped reader.
	statusBody := fmt.Sprintf(`{"id":"ev-st-1","type":2,"guild_id":"G-OPS","channel_id":"C-OPS","member":{"user":{"id":"D-READ"}},"data":{"name":"status","options":[{"name":"runId","value":%q}]}}`, pending[0].RunID)
	stRes := sendDiscord(nowTS, signDiscord(priv, nowTS, statusBody), statusBody, 200)
	if !strings.Contains(stRes.Body.String(), pending[0].RunID) || !strings.Contains(stRes.Body.String(), `"flags":64`) {
		t.Fatalf("unexpected discord status response: %s", stRes.Body)
	}

	// 6. Revoking mapped member immediately revokes Discord access.
	call("owner-key", "DELETE", "/api/v1/members/ap-dc", "", 204)
	afterRev := fmt.Sprintf(`{"id":"ev-after","type":2,"guild_id":"G-OPS","channel_id":"C-OPS","member":{"user":{"id":"D-APP"}},"data":{"name":"status","options":[{"name":"runId","value":%q}]}}`, pending[0].RunID)
	sendDiscord(nowTS, signDiscord(priv, nowTS, afterRev), afterRev, 403)
}
