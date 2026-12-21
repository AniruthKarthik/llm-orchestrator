package api

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func signWhatsApp(secret, body string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(body))
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func TestWhatsAppWebhookVerifyStatusesRBACAndDedup(t *testing.T) {
	const (
		verifyToken = "wa-verify-tok-123"
		appSecret   = "wa-app-secret-456"
	)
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
	sendWA := func(sig, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest("POST", "http://example.test/api/v1/channels/whatsapp/webhook", strings.NewReader(body))
		if sig != "" {
			r.Header.Set("X-Hub-Signature-256", sig)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("whatsapp event got %d want %d: %s", w.Code, want, w.Body)
		}
		return w
	}

	exp := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	call("owner-key", "PUT", "/api/v1/credentials/whatsapp-verify-token", fmt.Sprintf(`{"scope":{"agentId":"connector:whatsapp","provider":"whatsapp","action":"connector.client"},"secret":%q,"expiresAt":%q}`, verifyToken, exp), 204)
	call("owner-key", "PUT", "/api/v1/credentials/whatsapp-app-secret", fmt.Sprintf(`{"scope":{"agentId":"connector:whatsapp","provider":"whatsapp","action":"connector.client"},"secret":%q,"expiresAt":%q}`, appSecret, exp), 204)

	call("owner-key", "POST", "/api/v1/members", `{"id":"rd-wa","role":"reader","kind":"user"}`, 201)
	call("owner-key", "POST", "/api/v1/members", `{"id":"ap-wa","role":"approver","kind":"user"}`, 201)
	call("owner-key", "PUT", "/api/v1/channels/identities/whatsapp/15550001111", `{"memberId":"rd-wa","allowedChannels":["PN-OPS"],"enabled":true}`, 200)
	call("owner-key", "PUT", "/api/v1/channels/identities/whatsapp/15550002222", `{"memberId":"ap-wa","allowedChannels":["PN-OPS"],"enabled":true}`, 200)

	// 1. Webhook GET verification handshake.
	getVerify := func(qs string, want int) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "http://example.test/api/v1/channels/whatsapp/webhook?"+qs, nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("GET verify %s got %d want %d: %s", qs, w.Code, want, w.Body)
		}
		return w
	}
	getVerify("hub.mode=subscribe&hub.verify_token=wrong&hub.challenge=ch1", 403)
	getVerify("hub.mode=subscribe&hub.verify_token="+verifyToken+"&hub.challenge=<bad>", 400)
	vr := getVerify("hub.mode=subscribe&hub.verify_token="+verifyToken+"&hub.challenge=chal-999", 200)
	if vr.Body.String() != "chal-999" {
		t.Fatalf("expected challenge chal-999, got %q", vr.Body.String())
	}

	// 2. Signature and object validation.
	badObj := `{"object":"page","entry":[]}`
	sendWA("", badObj, 401)
	sendWA("sha256=deadbeef", badObj, 401)
	sendWA(signWhatsApp(appSecret, badObj), badObj, 400)

	// 3. Delivery statuses: distinct transitions recorded, duplicates flagged.
	stSent := `{"object":"whatsapp_business_account","entry":[{"changes":[{"field":"messages","value":{"metadata":{"phone_number_id":"PN-OPS"},"statuses":[{"id":"wamid.out1","status":"sent","recipient_id":"15550002222"}]}}]}]}`
	stDeliv := `{"object":"whatsapp_business_account","entry":[{"changes":[{"field":"messages","value":{"metadata":{"phone_number_id":"PN-OPS"},"statuses":[{"id":"wamid.out1","status":"delivered","recipient_id":"15550002222"},{"id":"wamid.out2","status":"failed","errors":[{"code":131047,"title":"Re-engagement"}]}]}}]}]}`
	r1 := sendWA(signWhatsApp(appSecret, stSent), stSent, 200)
	if !strings.Contains(r1.Body.String(), `"duplicate":false`) {
		t.Fatalf("expected fresh sent status: %s", r1.Body)
	}
	r2 := sendWA(signWhatsApp(appSecret, stSent), stSent, 200)
	if !strings.Contains(r2.Body.String(), `"duplicate":true`) {
		t.Fatalf("expected duplicate sent status: %s", r2.Body)
	}
	r3 := sendWA(signWhatsApp(appSecret, stDeliv), stDeliv, 200)
	if !strings.Contains(r3.Body.String(), `"delivered"`) || !strings.Contains(r3.Body.String(), `"errorCode":131047`) {
		t.Fatalf("expected delivered and failed errorCode: %s", r3.Body)
	}

	// Start a workflow awaiting approval.
	call("owner-key", "POST", "/api/v1/workflows", `{"id":"wf-wa-ap","name":"WA Gate","tasks":[{"id":"t1","name":"file.create","requiresApproval":true,"input":{"name":"w.txt","mediaType":"text/plain","content":"hi"}}]}`, 201)
	call("owner-key", "POST", "/api/v1/workflows/wf-wa-ap/execute", "", 202)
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

	wrapMsg := func(pnID, msgJSON string) string {
		return fmt.Sprintf(`{"object":"whatsapp_business_account","entry":[{"changes":[{"field":"messages","value":{"metadata":{"phone_number_id":%q},"messages":[%s]}}]}]}`, pnID, msgJSON)
	}
	btnID := fmt.Sprintf("approve:wf-wa-ap:t1:%s", pending[0].ID)

	// 4. Unmapped sender, disallowed phone_number_id, reader approve, unsupported type.
	unmapped := wrapMsg("PN-OPS", fmt.Sprintf(`{"id":"m-u","from":"15559999999","type":"interactive","interactive":{"button_reply":{"id":%q}}}`, btnID))
	badPN := wrapMsg("PN-OTHER", fmt.Sprintf(`{"id":"m-p","from":"15550002222","type":"interactive","interactive":{"button_reply":{"id":%q}}}`, btnID))
	lowRole := wrapMsg("PN-OPS", fmt.Sprintf(`{"id":"m-r","from":"15550001111","type":"interactive","interactive":{"button_reply":{"id":%q}}}`, btnID))
	unsup := wrapMsg("PN-OPS", `{"id":"m-img","from":"15550002222","type":"image"}`)
	sendWA(signWhatsApp(appSecret, unmapped), unmapped, 403)
	sendWA(signWhatsApp(appSecret, badPN), badPN, 403)
	sendWA(signWhatsApp(appSecret, lowRole), lowRole, 403)
	sendWA(signWhatsApp(appSecret, unsup), unsup, 400)

	// 5. Authorized interactive approve + duplicate dedup.
	okMsg := wrapMsg("PN-OPS", fmt.Sprintf(`{"id":"m-ok-1","from":"+15550002222","type":"interactive","interactive":{"button_reply":{"id":%q}}}`, btnID))
	okRes := sendWA(signWhatsApp(appSecret, okMsg), okMsg, 200)
	if !strings.Contains(okRes.Body.String(), `"decidedBy":"ap-wa"`) {
		t.Fatalf("unexpected approve response: %s", okRes.Body)
	}
	dupRes := sendWA(signWhatsApp(appSecret, okMsg), okMsg, 200)
	if !strings.Contains(dupRes.Body.String(), `"duplicate"`) {
		t.Fatalf("expected duplicate message ack: %s", dupRes.Body)
	}

	// 6. Text status command works for mapped reader.
	stCmd := wrapMsg("PN-OPS", fmt.Sprintf(`{"id":"m-st-1","from":"15550001111","type":"text","text":{"body":"status %s"}}`, pending[0].RunID))
	stRes := sendWA(signWhatsApp(appSecret, stCmd), stCmd, 200)
	if !strings.Contains(stRes.Body.String(), pending[0].RunID) {
		t.Fatalf("unexpected status response: %s", stRes.Body)
	}

	// 7. Revoking mapped member immediately revokes WhatsApp access.
	call("owner-key", "DELETE", "/api/v1/members/ap-wa", "", 204)
	afterRev := wrapMsg("PN-OPS", fmt.Sprintf(`{"id":"m-after","from":"15550002222","type":"text","text":{"body":"status %s"}}`, pending[0].RunID))
	sendWA(signWhatsApp(appSecret, afterRev), afterRev, 403)
}

