package api

import (
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/executor"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func signOrchTrigger(secret, ts, body string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(ts + "." + body))
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func TestEventTriggersOriginsDedupReplayRenewalAndFailures(t *testing.T) {
	server, db := testServer(t)
	server.apiKey = "owner-key"
	if err := server.EnableVault(testVaultKey(t)); err != nil {
		t.Fatal(err)
	}
	h := server.Routes()
	waitForResponse := make(chan struct{})
	unblock, stopWaiting := context.WithCancel(t.Context())
	defer stopWaiting()
	server.executor.UseWorkflowMiddleware(func(next executor.WorkflowHandler) executor.WorkflowHandler {
		return func(ctx context.Context, wf *core.Workflow) error {
			if wf.ID == "wf-tr-ok" {
				select {
				case <-waitForResponse:
				case <-unblock.Done():
					return unblock.Err()
				}
			}
			return next(ctx, wf)
		}
	})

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

	opRes := call("owner-key", "POST", "/api/v1/members", `{"id":"op-tr","role":"operator","kind":"user"}`, 201)
	var op struct{ Key string }
	_ = json.Unmarshal(opRes.Body.Bytes(), &op)
	rdRes := call("owner-key", "POST", "/api/v1/members", `{"id":"rd-tr","role":"reader","kind":"user"}`, 201)
	var rd struct{ Key string }
	_ = json.Unmarshal(rdRes.Body.Bytes(), &rd)

	// Target workflow & failing workflow.
	call("owner-key", "POST", "/api/v1/workflows", `{"id":"wf-tr-ok","name":"Trigger OK","tasks":[{"id":"t1","name":"file.create","input":{"name":"ev.txt","mediaType":"text/plain","content":"ok"}}]}`, 201)
	call("owner-key", "POST", "/api/v1/workflows", `{"id":"wf-tr-drv","name":"Drive","tasks":[{"id":"t1","name":"file.create","input":{"name":"d.txt","mediaType":"text/plain","content":"ok"}}]}`, 201)
	call("owner-key", "POST", "/api/v1/workflows", `{"id":"wf-tr-sl","name":"Slack","tasks":[{"id":"t1","name":"file.create","input":{"name":"s.txt","mediaType":"text/plain","content":"ok"}}]}`, 201)
	call("owner-key", "POST", "/api/v1/workflows", `{"id":"wf-tr-dc","name":"Discord","tasks":[{"id":"t1","name":"file.create","input":{"name":"dc.txt","mediaType":"text/plain","content":"ok"}}]}`, 201)
	call("owner-key", "POST", "/api/v1/workflows", `{"id":"wf-tr-wa","name":"WA","tasks":[{"id":"t1","name":"file.create","input":{"name":"wa.txt","mediaType":"text/plain","content":"ok"}}]}`, 201)
	call("owner-key", "POST", "/api/v1/workflows", `{"id":"wf-tr-bad","name":"Trigger Bad","tasks":[{"id":"t1","name":"nonexistent.worker","input":{}}]}`, 201)

	exp := time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)
	putSecret := func(credID, triggerID, source, secret string) {
		call("owner-key", "PUT", "/api/v1/credentials/"+credID,
			fmt.Sprintf(`{"scope":{"agentId":"connector:trigger:%s","provider":%q,"action":"connector.client"},"secret":%q,"expiresAt":%q}`, triggerID, source, secret, exp), 204)
	}
	const whSecret = "wh-secret-111"
	const drvToken = "drv-chan-token-222"
	const slSecret = "sl-secret-333"
	dcPub, dcPriv, _ := ed25519.GenerateKey(rand.Reader)
	const waSecret = "wa-secret-444"

	putSecret("sec-wh", "trg-wh", "webhook", whSecret)
	putSecret("sec-wh2", "trg-fail", "webhook", "other-secret-999")
	putSecret("sec-drv", "trg-drv", "drive", drvToken)
	putSecret("sec-sl", "trg-sl", "slack", slSecret)
	putSecret("sec-dc", "trg-dc", "discord", hex.EncodeToString(dcPub))
	putSecret("sec-wa", "trg-wa", "whatsapp", waSecret)

	// Reader denied creating trigger; operator creates multi-source triggers.
	call(rd.Key, "POST", "/api/v1/triggers", `{"id":"trg-wh","source":"webhook","workflowId":"wf-tr-ok","secretRef":"sec-wh","enabled":true}`, 403)
	call(op.Key, "POST", "/api/v1/triggers", `{"id":"trg-wh","name":"Generic WH","source":"webhook","eventType":"lead.created","workflowId":"wf-tr-ok","secretRef":"sec-wh","enabled":true,"maxSkewSeconds":300}`, 201)
	call(op.Key, "POST", "/api/v1/triggers", `{"id":"trg-fail","source":"webhook","workflowId":"wf-tr-bad","secretRef":"sec-wh2","enabled":true,"maxSkewSeconds":300}`, 201)
	call(op.Key, "POST", "/api/v1/triggers", `{"id":"trg-drv","source":"drive","workflowId":"wf-tr-drv","secretRef":"sec-drv","enabled":true}`, 201)
	call(op.Key, "POST", "/api/v1/triggers", `{"id":"trg-sl","source":"slack","workflowId":"wf-tr-sl","secretRef":"sec-sl","enabled":true}`, 201)
	call(op.Key, "POST", "/api/v1/triggers", `{"id":"trg-dc","source":"discord","workflowId":"wf-tr-dc","secretRef":"sec-dc","enabled":true}`, 201)
	call(op.Key, "POST", "/api/v1/triggers", `{"id":"trg-wa","source":"whatsapp","workflowId":"wf-tr-wa","secretRef":"sec-wa","enabled":true}`, 201)

	nowTS := strconv.FormatInt(time.Now().Unix(), 10)
	staleTS := strconv.FormatInt(time.Now().Add(-15*time.Minute).Unix(), 10)

	postEvent := func(path string, headers map[string]string, body string, want int) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "http://example.test"+path, strings.NewReader(body))
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		r = r.WithContext(ctx)
		for k, v := range headers {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("POST %s got %d want %d: %s", path, w.Code, want, w.Body)
		}
		return w
	}

	// 1. Invalid, cross-trigger secret, replayed/stale timestamp, and malformed JSON -> REJECTED visible in history.
	body := `{"deliveryId":"d-1","eventType":"lead.created","email":"a@b.test","token":"secret-leak"}`
	postEvent("/api/v1/triggers/trg-wh/events", map[string]string{"X-Orch-Timestamp": nowTS, "X-Orch-Signature": "sha256=bad"}, body, 401)
	postEvent("/api/v1/triggers/trg-wh/events", map[string]string{"X-Orch-Timestamp": nowTS, "X-Orch-Signature": signOrchTrigger("other-secret-999", nowTS, body)}, body, 401)
	postEvent("/api/v1/triggers/trg-wh/events", map[string]string{"X-Orch-Timestamp": staleTS, "X-Orch-Signature": signOrchTrigger(whSecret, staleTS, body)}, body, 401)
	badJSON := `{not-json`
	postEvent("/api/v1/triggers/trg-wh/events", map[string]string{"X-Orch-Timestamp": nowTS, "X-Orch-Signature": signOrchTrigger(whSecret, nowTS, badJSON)}, badJSON, 400)
	rejRes := call(rd.Key, "GET", "/api/v1/triggers/trg-wh/deliveries?status=REJECTED", "", 200)
	if !strings.Contains(rejRes.Body.String(), `"REJECTED"`) {
		t.Fatalf("expected REJECTED deliveries visible: %s", rejRes.Body)
	}

	// 2. EventType filter ignores unrelated events.
	otherEv := `{"deliveryId":"d-ign","eventType":"other.event"}`
	ignRes := postEvent("/api/v1/triggers/trg-wh/events", map[string]string{"X-Orch-Timestamp": nowTS, "X-Orch-Signature": signOrchTrigger(whSecret, nowTS, otherEv)}, otherEv, 202)
	if !strings.Contains(ignRes.Body.String(), `"ignored"`) {
		t.Fatalf("expected ignored response, got %s", ignRes.Body)
	}

	// 3. Valid generic webhook dispatches; duplicate deliveryId deduplicates.
	okRes := postEvent("/api/v1/triggers/trg-wh/events", map[string]string{"X-Orch-Timestamp": nowTS, "X-Orch-Signature": signOrchTrigger(whSecret, nowTS, body)}, body, 202)
	close(waitForResponse)
	if !strings.Contains(okRes.Body.String(), `"dispatched"`) {
		t.Fatalf("expected dispatched, got %s", okRes.Body)
	}
	var accepted struct{ RunID string }
	if err := json.Unmarshal(okRes.Body.Bytes(), &accepted); err != nil {
		t.Fatal(err)
	}
	wait, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := server.executor.Wait(wait); err != nil {
		t.Fatal(err)
	}
	if run, err := db.GetRunSummary(wait, accepted.RunID); err != nil || run.Status != "COMPLETED" {
		t.Fatalf("accepted trigger must finish after its HTTP request ends: status=%s err=%v", run.Status, err)
	}
	dupRes := postEvent("/api/v1/triggers/trg-wh/events", map[string]string{"X-Orch-Timestamp": nowTS, "X-Orch-Signature": signOrchTrigger(whSecret, nowTS, body)}, body, 200)
	if !strings.Contains(dupRes.Body.String(), `"duplicate"`) {
		t.Fatalf("expected duplicate, got %s", dupRes.Body)
	}

	// 4. Drive push channel verification updates cursor and subscription expiry; manual /renew works.
	drvExp := time.Now().Add(48 * time.Hour).UTC().Format(time.RFC1123)
	drvBody := `{"cursor":"page-42"}`
	postEvent("/api/v1/triggers/trg-drv/events", map[string]string{
		"X-Goog-Channel-Token":      drvToken,
		"X-Goog-Message-Number":     "7",
		"X-Goog-Resource-State":     "change",
		"X-Goog-Channel-Expiration": drvExp,
	}, drvBody, 202)
	drvGot := call(rd.Key, "GET", "/api/v1/triggers/trg-drv", "", 200)
	if !strings.Contains(drvGot.Body.String(), `"cursor":"page-42"`) {
		t.Fatalf("expected persisted drive cursor page-42, got %s", drvGot.Body)
	}
	newExp := time.Now().Add(12 * time.Hour).UTC().Format(time.RFC3339)
	ren := call(op.Key, "POST", "/api/v1/triggers/trg-drv/renew", fmt.Sprintf(`{"subscriptionId":"sub-9","subscriptionExpiresAt":%q}`, newExp), 200)
	if !strings.Contains(ren.Body.String(), `"expiringSoon":true`) || !strings.Contains(ren.Body.String(), `"sub-9"`) {
		t.Fatalf("unexpected renew response: %s", ren.Body)
	}

	// 5. Slack, Discord, and WhatsApp signed triggers dispatch cleanly through the unified router.
	slBody := `{"event_id":"sl-1","type":"message"}`
	postEvent("/api/v1/triggers/trg-sl/events", map[string]string{"X-Slack-Request-Timestamp": nowTS, "X-Slack-Signature": signSlack(slSecret, nowTS, slBody)}, slBody, 202)
	dcBody := `{"id":"dc-1","type":"command"}`
	postEvent("/api/v1/triggers/trg-dc/events", map[string]string{"X-Signature-Timestamp": nowTS, "X-Signature-Ed25519": signDiscord(dcPriv, nowTS, dcBody)}, dcBody, 202)
	waBody := `{"id":"wa-1","type":"message"}`
	postEvent("/api/v1/triggers/trg-wa/events", map[string]string{"X-Hub-Signature-256": signWhatsApp(waSecret, waBody)}, waBody, 202)

	// 6. Failed workflow run records FAILED delivery status visibly.
	failBody := `{"deliveryId":"f-1","eventType":"boom"}`
	postEvent("/api/v1/triggers/trg-fail/events", map[string]string{"X-Orch-Timestamp": nowTS, "X-Orch-Signature": signOrchTrigger("other-secret-999", nowTS, failBody)}, failBody, 202)
	deadline := time.Now().Add(3 * time.Second)
	seenFail := false
	for time.Now().Before(deadline) {
		fr := call(rd.Key, "GET", "/api/v1/triggers/trg-fail/deliveries?status=FAILED", "", 200)
		if strings.Contains(fr.Body.String(), `"FAILED"`) {
			seenFail = true
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !seenFail {
		t.Fatal("expected FAILED trigger delivery recorded when target workflow fails")
	}

	// 7. Paused trigger rejects deliveries with 403.
	call(op.Key, "PUT", "/api/v1/triggers/trg-wh", `{"source":"webhook","workflowId":"wf-tr-ok","secretRef":"sec-wh","enabled":false}`, 200)
	postEvent("/api/v1/triggers/trg-wh/events", map[string]string{"X-Orch-Timestamp": nowTS, "X-Orch-Signature": signOrchTrigger(whSecret, nowTS, body)}, body, 403)
}

type webhookRunStore struct {
	store.Store
	unavailable atomic.Bool
}

func (s *webhookRunStore) CreateRun(ctx context.Context, run store.RunRecord, tasks []store.TaskRecord, artifacts []store.ArtifactRecord) error {
	if s.unavailable.Swap(false) {
		return store.ErrUnavailable
	}
	return s.Store.CreateRun(ctx, run, tasks, artifacts)
}

func TestWebhookRetryRecoversAdmission(t *testing.T) {
	db := store.NewMemoryStore()
	backend := &webhookRunStore{Store: db}
	server := newTestServer(t, backend)
	server.apiKey = "owner-key"
	if err := server.EnableVault(testVaultKey(t)); err != nil {
		t.Fatal(err)
	}
	handler := server.Routes()
	call := func(method, path, body, key string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "http://example.test"+path, strings.NewReader(body))
		if key != "" {
			r.Header.Set("Authorization", "Bearer "+key)
		} else {
			ts := strconv.FormatInt(time.Now().Unix(), 10)
			r.Header.Set("X-Orch-Timestamp", ts)
			r.Header.Set("X-Orch-Signature", signOrchTrigger("fixture-secret", ts, body))
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s: got %d want %d: %s", method, path, w.Code, want, w.Body)
		}
		return w
	}
	member := call("POST", "/api/v1/members", `{"id":"hook-operator","role":"operator","kind":"user"}`, "owner-key", 201)
	var op struct{ Key string }
	if err := json.Unmarshal(member.Body.Bytes(), &op); err != nil {
		t.Fatal(err)
	}
	call("POST", "/api/v1/workflows", `{"id":"hook-workflow","name":"Hook","tasks":[{"id":"output","name":"file.create","input":{"name":"out.txt","mediaType":"text/plain","content":"ok"}}]}`, "owner-key", 201)
	call("PUT", "/api/v1/credentials/hook-secret", fmt.Sprintf(`{"scope":{"agentId":"connector:trigger:hook","provider":"webhook","action":"connector.client"},"secret":"fixture-secret","expiresAt":%q}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339)), "owner-key", 204)
	call("POST", "/api/v1/triggers", `{"id":"hook","source":"webhook","workflowId":"hook-workflow","secretRef":"hook-secret","enabled":true,"cursor":"original"}`, op.Key, 201)

	const path = "/api/v1/triggers/hook/events"
	if _, err := db.PutEventTrigger(t.Context(), store.EventTrigger{
		ID: "legacy", Source: "webhook", WorkflowID: "hook-workflow", SecretRef: "legacy-secret",
		Enabled: true, CreatedBy: "owner",
	}); err != nil {
		t.Fatal(err)
	}
	call("PUT", "/api/v1/credentials/legacy-secret", fmt.Sprintf(`{"scope":{"agentId":"connector:trigger:legacy","provider":"webhook","action":"connector.client"},"secret":"fixture-secret","expiresAt":%q}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339)), "owner-key", 204)
	call("POST", "/api/v1/triggers/legacy/events", `{"deliveryId":"old-1"}`, "", 403)
	call("PUT", "/api/v1/triggers/legacy", `{"source":"webhook","workflowId":"hook-workflow","secretRef":"legacy-secret","enabled":true,"createdBy":"owner"}`, op.Key, 200)
	reEnrolled, err := db.GetEventTrigger(t.Context(), "legacy")
	if err != nil || reEnrolled.ExecutionIdentity.MemberID != "hook-operator" || reEnrolled.CreatedBy != "owner" {
		t.Fatalf("re-enrolled actor = %q, historical actor = %q, err = %v", reEnrolled.ExecutionIdentity.MemberID, reEnrolled.CreatedBy, err)
	}
	const event = `{"deliveryId":"delivery-1","cursor":"next"}`
	backend.unavailable.Store(true)
	call("POST", path, event, "", 503)
	state, err := db.GetEventTrigger(t.Context(), "hook")
	if err != nil || state.Cursor != "original" {
		t.Errorf("cursor after failed admission = %q, err = %v", state.Cursor, err)
	}
	deliveries, err := db.ListTriggerDeliveries(t.Context(), "hook", "", 10)
	if err != nil || len(deliveries) != 0 {
		t.Errorf("deliveries after failed admission = %+v, err = %v", deliveries, err)
	}

	response := call("POST", path, event, "", 202)
	var accepted struct{ RunID string }
	if err := json.Unmarshal(response.Body.Bytes(), &accepted); err != nil || accepted.RunID == "" {
		t.Fatalf("response = %s, err = %v", response.Body, err)
	}
	detail, err := db.GetRun(t.Context(), accepted.RunID)
	if err != nil || detail.Definition.RequestedBy != "hook-operator" {
		t.Fatalf("admitted sender = %q, err = %v", detail.Definition.RequestedBy, err)
	}
	state, err = db.GetEventTrigger(t.Context(), "hook")
	if err != nil || state.Cursor != "next" {
		t.Fatalf("committed cursor = %q, err = %v", state.Cursor, err)
	}
	duplicate := call("POST", path, event, "", 200)
	if !strings.Contains(duplicate.Body.String(), accepted.RunID) {
		t.Fatalf("duplicate response = %s, want run ID %s", duplicate.Body, accepted.RunID)
	}
	wait, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := server.executor.Wait(wait); err != nil {
		t.Fatal(err)
	}
	if err := db.SetMemberRole(t.Context(), "hook-operator", "reader"); err != nil {
		t.Fatal(err)
	}
	call("POST", path, `{"deliveryId":"delivery-2","cursor":"discard"}`, "", 403)
	deliveries, err = db.ListTriggerDeliveries(t.Context(), "hook", "", 10)
	if err != nil || len(deliveries) != 1 || deliveries[0].RunID != accepted.RunID {
		t.Fatalf("committed deliveries = %+v, err = %v", deliveries, err)
	}
	call("DELETE", "/api/v1/triggers/hook", "", "owner-key", 204)
	call("POST", "/api/v1/triggers", `{"id":"hook","source":"webhook","workflowId":"hook-workflow","secretRef":"hook-secret","enabled":true}`, "owner-key", 201)
	recreated := call("POST", path, event, "", 202)
	if strings.Contains(recreated.Body.String(), accepted.RunID) {
		t.Fatalf("recreated trigger reused run %s", accepted.RunID)
	}
}
