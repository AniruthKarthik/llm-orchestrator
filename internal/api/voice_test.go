package api

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/secrets"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func signVoiceWebhook(secret string, ts time.Time, body []byte) (string, string) {
	tsStr := strconv.FormatInt(ts.Unix(), 10)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("v0:" + tsStr + ":"))
	mac.Write(body)
	return tsStr, "v0=" + hex.EncodeToString(mac.Sum(nil))
}

type unavailableVoiceGoalStore struct {
	store.Store
	offline atomic.Bool
}

func (s *unavailableVoiceGoalStore) CreateRun(ctx context.Context, run store.RunRecord, tasks []store.TaskRecord, artifacts []store.ArtifactRecord) error {
	if run.Definition.GoalPlan != nil && s.offline.Swap(false) {
		return store.ErrUnavailable
	}
	return s.Store.CreateRun(ctx, run, tasks, artifacts)
}

func TestVoiceWebhookConsentGoalsHandoffCancelRBACAndRetention(t *testing.T) {
	ctx := t.Context()
	db := store.NewMemoryStore()
	backend := &unavailableVoiceGoalStore{Store: db}
	srv := newTestServer(t, backend)
	srv.apiKey = strings.Repeat("k", 32)
	if err := srv.EnableVault("MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="); err != nil {
		t.Fatal(err)
	}
	webhookSecret := "voice-signing-secret-test-value"
	if err := srv.vault.Put(ctx, voiceWebhookCredID, secrets.Scope{AgentID: "connector:voice", Provider: "voice", Action: "connector.client"}, webhookSecret, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	handler := srv.Routes()

	createMember := func(id, role string) string {
		body, _ := json.Marshal(map[string]any{"id": id, "kind": "user", "role": role})
		req := httptest.NewRequest(http.MethodPost, "/api/v1/members", bytes.NewReader(body))
		req.Header.Set("X-API-Key", srv.apiKey)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusCreated {
			t.Fatalf("create member %s failed: %d %s", id, rec.Code, rec.Body.String())
		}
		var out struct {
			Key string `json:"key"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out.Key
	}
	_ = createMember("op-voice", "operator")
	readerKey := createMember("rd-voice", "reader")

	if _, err := db.PutChannelIdentity(ctx, store.ChannelIdentity{
		Channel: "voice", ExternalUserID: "+15551112222", MemberID: "op-voice", AllowedChannels: []string{"+15550009999"}, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.PutChannelIdentity(ctx, store.ChannelIdentity{
		Channel: "voice", ExternalUserID: "+15553334444", MemberID: "rd-voice", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	// Publish one discoverable specialist agent for bounded voice goal tests.
	if _, err := db.SaveAgentVersion(ctx, core.AgentSpec{
		ID: "voice-helper", Name: "Voice Helper", Role: "EXECUTOR", Capabilities: []string{"status"}, SystemPrompt: "Reply concisely.",
	}, "owner"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.PublishAgentVersion(ctx, "voice-helper", 1); err != nil {
		t.Fatal(err)
	}

	send := func(payload map[string]any, ts time.Time, sigOverride string) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(payload)
		tsHdr, sigHdr := signVoiceWebhook(webhookSecret, ts, raw)
		if sigOverride != "" {
			sigHdr = sigOverride
		}
		req := httptest.NewRequest(http.MethodPost, "/api/v1/channels/voice/webhook", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Voice-Timestamp", tsHdr)
		req.Header.Set("X-Voice-Signature", sigHdr)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	now := time.Now()
	// 1. Invalid signature & stale replay rejected
	if rec := send(map[string]any{"event": "call.start", "deliveryId": "d0", "callId": "c0", "from": "+15551112222"}, now, "v0=deadbeef"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 bad signature, got %d", rec.Code)
	}
	if rec := send(map[string]any{"event": "call.start", "deliveryId": "d0", "callId": "c0", "from": "+15551112222"}, now.Add(-10*time.Minute), ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 stale timestamp, got %d", rec.Code)
	}

	// 2. Unmapped caller, wrong room, and reader role denied
	if rec := send(map[string]any{"event": "call.start", "deliveryId": "d1", "callId": "c1", "from": "+19999999999"}, now, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 unmapped caller, got %d", rec.Code)
	}
	if rec := send(map[string]any{"event": "call.start", "deliveryId": "d2", "callId": "c1", "from": "+15551112222", "roomId": "+15558887777"}, now, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 disallowed room, got %d", rec.Code)
	}
	if rec := send(map[string]any{"event": "call.start", "deliveryId": "d3", "callId": "c1", "from": "+15553334444"}, now, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 reader role, got %d", rec.Code)
	}

	// 3. Consent gate blocks goal execution and drops transcript text
	rec := send(map[string]any{
		"event": "call.turn", "deliveryId": "d-noconsent", "callId": "c-main", "from": "+15551112222",
		"roomId": "+15550009999", "consentGranted": false, "transcript": "sensitive text before consent",
	}, now, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("consent gate failed: %d %s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out["status"] != store.VoiceStatusConsentRequired || out["fallbackAction"] != "request_consent" || out["goalRunId"] != "" {
		t.Fatalf("expected CONSENT_REQUIRED without goal run, got %+v", out)
	}
	vs, err := db.GetVoiceSession(ctx, "c-main")
	if err != nil || vs.Transcript != "" || vs.ConsentGranted {
		t.Fatalf("pre-consent transcript must not be retained: %+v (%v)", vs, err)
	}

	// 4. Cross-caller access to existing callId denied
	if rec := send(map[string]any{"event": "call.cancel", "deliveryId": "d-hijack", "callId": "c-main", "from": "+15553334444"}, now, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 cross-caller hijack, got %d", rec.Code)
	}

	// 5. Granted consent with missing capability falls back safely to HANDOFF_REQUESTED
	rec = send(map[string]any{
		"event": "call.turn", "deliveryId": "d-fallback", "callId": "c-fallback", "from": "+15551112222",
		"roomId": "+15550009999", "consentGranted": true, "transcript": "check status",
		"requiredCapabilities": []string{"nonexistent_cap"},
	}, now, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("fallback turn failed: %d %s", rec.Code, rec.Body.String())
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out["status"] != store.VoiceStatusHandoffRequested || out["fallbackAction"] != "handoff" || out["handoffReason"] != "goal_unavailable" {
		t.Fatalf("expected safe handoff fallback, got %+v", out)
	}

	// 5b. Granted consent with discoverable specialist invokes bounded goal, then call.cancel cancels it.
	goalTurn := map[string]any{
		"event": "call.turn", "deliveryId": "d-goal", "callId": "c-goal", "from": "+15551112222",
		"roomId": "+15550009999", "consentGranted": true, "transcript": "check status",
		"requiredCapabilities": []string{"status"},
	}
	backend.offline.Store(true)
	unavailable := send(goalTurn, now, "")
	if unavailable.Code != http.StatusServiceUnavailable {
		t.Errorf("goal admission write failure = %d, want 503: %s", unavailable.Code, unavailable.Body)
	}
	rec = send(goalTurn, now, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("goal turn failed: %d %s", rec.Code, rec.Body.String())
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	goalRunID, _ := out["goalRunId"].(string)
	if out["status"] != store.VoiceStatusResponded || goalRunID == "" {
		t.Fatalf("expected RESPONDED with goalRunId, got %+v", out)
	}
	cancelTurn := send(map[string]any{
		"event": "call.cancel", "deliveryId": "d-goal-cancel", "callId": "c-goal", "from": "+15551112222",
		"roomId": "+15550009999",
	}, now, "")
	if cancelTurn.Code != http.StatusOK {
		t.Fatalf("call.cancel failed: %d %s", cancelTurn.Code, cancelTurn.Body.String())
	}
	_ = json.Unmarshal(cancelTurn.Body.Bytes(), &out)
	if out["status"] != store.VoiceStatusCanceled {
		t.Fatalf("expected CANCELED after call.cancel, got %+v", out)
	}

	reopen := send(map[string]any{
		"event": "call.start", "deliveryId": "d-closed-reopen", "callId": "c-goal", "from": "+15551112222",
		"roomId": "+15550009999", "consentGranted": true,
	}, now, "")
	if reopen.Code != http.StatusConflict {
		t.Fatalf("canceled call was reopened: %d %s", reopen.Code, reopen.Body)
	}

	// 6. Escalation phrase triggers human handoff; duplicate deliveryId deduplicates
	rec = send(map[string]any{
		"event": "call.turn", "deliveryId": "d-esc", "callId": "c-main", "from": "+15551112222",
		"roomId": "+15550009999", "consentGranted": true, "transcript": "Please let me speak to a human sk-secret1234567890",
	}, now, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("escalation failed: %d %s", rec.Code, rec.Body.String())
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out["status"] != store.VoiceStatusHandoffRequested || out["handoffTarget"] != defaultHandoffTarget {
		t.Fatalf("expected HANDOFF_REQUESTED, got %+v", out)
	}
	vs, _ = db.GetVoiceSession(ctx, "c-main")
	if strings.Contains(vs.Transcript, "sk-secret1234567890") {
		t.Fatalf("transcript leaked secret: %q", vs.Transcript)
	}

	dup := send(map[string]any{
		"event": "call.turn", "deliveryId": "d-esc", "callId": "c-main", "from": "+15551112222",
		"roomId": "+15550009999", "consentGranted": true, "transcript": "duplicate",
	}, now, "")
	_ = json.Unmarshal(dup.Body.Bytes(), &out)
	if out["status"] != "duplicate" {
		t.Fatalf("expected duplicate delivery response, got %+v", out)
	}

	// 7. Operator routes enforce RBAC & support cancel/handoff/prune
	getReq := httptest.NewRequest(http.MethodGet, "/api/v1/voice/sessions", nil)
	getReq.Header.Set("X-API-Key", readerKey)
	getRec := httptest.NewRecorder()
	handler.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("reader should read voice sessions, got %d", getRec.Code)
	}

	cancelReq := httptest.NewRequest(http.MethodPost, "/api/v1/voice/sessions/c-main/cancel", nil)
	cancelReq.Header.Set("X-API-Key", readerKey)
	cancelRec := httptest.NewRecorder()
	handler.ServeHTTP(cancelRec, cancelReq)
	if cancelRec.Code != http.StatusForbidden {
		t.Fatalf("reader must get 403 canceling voice session, got %d", cancelRec.Code)
	}

	ownerCancel := httptest.NewRequest(http.MethodPost, "/api/v1/voice/sessions/c-main/cancel", nil)
	ownerCancel.Header.Set("X-API-Key", srv.apiKey)
	ownerCancelRec := httptest.NewRecorder()
	handler.ServeHTTP(ownerCancelRec, ownerCancel)
	if ownerCancelRec.Code != http.StatusOK {
		t.Fatalf("owner cancel failed: %d %s", ownerCancelRec.Code, ownerCancelRec.Body.String())
	}

	// 8. Expired voice session hidden and pruned
	if _, err := db.PutVoiceSession(ctx, store.VoiceSession{
		CallID: "c-old", ExternalUserID: "+15551112222", MemberID: "op-voice",
		Status: store.VoiceStatusEnded, RetentionExpiresAt: time.Now().UTC().Add(-time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	oldReq := httptest.NewRequest(http.MethodGet, "/api/v1/voice/sessions/c-old", nil)
	oldReq.Header.Set("X-API-Key", srv.apiKey)
	oldRec := httptest.NewRecorder()
	handler.ServeHTTP(oldRec, oldReq)
	if oldRec.Code != http.StatusNotFound {
		t.Fatalf("expired voice session should return 404, got %d", oldRec.Code)
	}
	pruneReq := httptest.NewRequest(http.MethodPost, "/api/v1/voice/sessions/prune", nil)
	pruneReq.Header.Set("X-API-Key", srv.apiKey)
	pruneRec := httptest.NewRecorder()
	handler.ServeHTTP(pruneRec, pruneReq)
	if pruneRec.Code != http.StatusOK || !strings.Contains(pruneRec.Body.String(), `"pruned":1`) {
		t.Fatalf("expected pruned=1, got %d %s", pruneRec.Code, pruneRec.Body.String())
	}
}
