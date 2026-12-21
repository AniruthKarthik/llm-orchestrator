package api

import (
	"crypto/hmac"
	"crypto/sha256"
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

func signSlack(secret, ts, body string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("v0:" + ts + ":" + body))
	return "v0=" + hex.EncodeToString(mac.Sum(nil))
}

func TestSlackSignedEventsIdentityMappingRBACAndDedup(t *testing.T) {
	const signingSecret = "slack-signing-secret-xyz123"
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
	sendSlack := func(ts, sig, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest("POST", "http://example.test/api/v1/channels/slack/events", strings.NewReader(body))
		r.Header.Set("X-Slack-Request-Timestamp", ts)
		r.Header.Set("X-Slack-Signature", sig)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("slack event got %d want %d: %s", w.Code, want, w.Body)
		}
		return w
	}

	exp := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	call("owner-key", "PUT", "/api/v1/credentials/slack-signing-secret", fmt.Sprintf(`{"scope":{"agentId":"connector:slack","provider":"slack","action":"connector.client"},"secret":%q,"expiresAt":%q}`, signingSecret, exp), 204)

	// Create reader & approver members.
	call("owner-key", "POST", "/api/v1/members", `{"id":"rd-slack","role":"reader","kind":"user"}`, 201)
	call("owner-key", "POST", "/api/v1/members", `{"id":"ap-slack","role":"approver","kind":"user"}`, 201)
	// Non-owner cannot bind channel identities.
	call("owner-key", "POST", "/api/v1/members", `{"id":"op-1","role":"operator","kind":"user"}`, 201)
	opRes := call("owner-key", "POST", "/api/v1/members", `{"id":"op-2","role":"operator","kind":"user"}`, 201)
	var op struct{ Key string }
	_ = json.Unmarshal(opRes.Body.Bytes(), &op)
	call(op.Key, "PUT", "/api/v1/channels/identities/slack/U-APP", `{"memberId":"ap-slack","allowedChannels":["C-OPS"],"enabled":true}`, 403)

	// Owner maps Slack users to platform identities.
	call("owner-key", "PUT", "/api/v1/channels/identities/slack/U-READ", `{"memberId":"rd-slack","allowedChannels":["C-OPS"],"enabled":true}`, 200)
	call("owner-key", "PUT", "/api/v1/channels/identities/slack/U-APP", `{"memberId":"ap-slack","allowedChannels":["C-OPS"],"enabled":true}`, 200)

	nowTS := strconv.FormatInt(time.Now().Unix(), 10)
	staleTS := strconv.FormatInt(time.Now().Add(-10*time.Minute).Unix(), 10)

	// 1. Signature & replay checks.
	chal := `{"type":"url_verification","challenge":"abc123"}`
	sendSlack(nowTS, "v0=bad", chal, 401)
	sendSlack(staleTS, signSlack(signingSecret, staleTS, chal), chal, 401)
	chalRes := sendSlack(nowTS, signSlack(signingSecret, nowTS, chal), chal, 200)
	if !strings.Contains(chalRes.Body.String(), `"abc123"`) {
		t.Fatalf("challenge mismatch: %s", chalRes.Body)
	}

	// Start a workflow awaiting approval.
	call("owner-key", "POST", "/api/v1/workflows", `{"id":"wf-sl-ap","name":"Slack Gate","tasks":[{"id":"t1","name":"file.create","requiresApproval":true,"input":{"name":"s.txt","mediaType":"text/plain","content":"hi"}}]}`, 201)
	call("owner-key", "POST", "/api/v1/workflows/wf-sl-ap/execute", "", 202)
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

	// 2. Unmapped user, wrong channel, and reader role attempting approve all rejected with 403.
	for name, body := range map[string]string{
		"unmapped":  fmt.Sprintf(`{"event_id":"ev-u","user_id":"U-NOBODY","channel_id":"C-OPS","action":"approve","workflowId":"wf-sl-ap","taskId":"t1","approvalId":%q}`, pending[0].ID),
		"bad room":  fmt.Sprintf(`{"event_id":"ev-r","user_id":"U-APP","channel_id":"C-RANDOM","action":"approve","workflowId":"wf-sl-ap","taskId":"t1","approvalId":%q}`, pending[0].ID),
		"low role":  fmt.Sprintf(`{"event_id":"ev-l","user_id":"U-READ","channel_id":"C-OPS","action":"approve","workflowId":"wf-sl-ap","taskId":"t1","approvalId":%q}`, pending[0].ID),
	} {
		_ = name
		sendSlack(nowTS, signSlack(signingSecret, nowTS, body), body, 403)
	}

	// 3. Authorized approver approves from permitted channel; duplicate event_id deduplicates.
	okBody := fmt.Sprintf(`{"event_id":"ev-ok-1","user_id":"U-APP","channel_id":"C-OPS","thread_ts":"1700.1","action":"approve","workflowId":"wf-sl-ap","taskId":"t1","approvalId":%q,"reason":"lgtm"}`, pending[0].ID)
	okRes := sendSlack(nowTS, signSlack(signingSecret, nowTS, okBody), okBody, 200)
	if !strings.Contains(okRes.Body.String(), `"decidedBy":"ap-slack"`) || !strings.Contains(okRes.Body.String(), `"thread_ts":"1700.1"`) {
		t.Fatalf("unexpected slack approval response: %s", okRes.Body)
	}
	dupRes := sendSlack(nowTS, signSlack(signingSecret, nowTS, okBody), okBody, 200)
	if !strings.Contains(dupRes.Body.String(), `"duplicate"`) {
		t.Fatalf("expected duplicate delivery ack, got %s", dupRes.Body)
	}

	// 4. Revoking the mapped workspace member immediately revokes Slack access.
	call("owner-key", "DELETE", "/api/v1/members/ap-slack", "", 204)
	afterRev := `{"event_id":"ev-after","user_id":"U-APP","channel_id":"C-OPS","command":"status","runId":"missing"}`
	sendSlack(nowTS, signSlack(signingSecret, nowTS, afterRev), afterRev, 403)
}

