package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/secrets"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func TestGmailApprovalRejectRetryAndUncertainEffectAPI(t *testing.T) {
	var sendCalls, fail500 atomic.Int32
	const token = "gws-api-gmail-token"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sendCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if fail500.Load() == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"upstream timeout"}`))
			return
		}
		_, _ = w.Write([]byte(`{"id":"msg-ok-1","threadId":"th-1"}`))
	}))
	defer srv.Close()

	server, storage := testServer(t)
	server.apiKey = "owner-key"
	if err := server.EnableVault(testVaultKey(t)); err != nil {
		t.Fatal(err)
	}
	h := server.Routes()

	call := func(key, method, path, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "http://example.test"+path, strings.NewReader(body))
		r.Header.Set("Origin", "http://example.test")
		r.Header.Set("Authorization", "Bearer "+key)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s got %d want %d: %s", method, path, w.Code, want, w.Body)
		}
		return w
	}

	apRes := call("owner-key", "POST", "/api/v1/members", `{"id":"ap-gm","role":"approver","kind":"user"}`, 201)
	var ap struct{ Key string }
	_ = json.Unmarshal(apRes.Body.Bytes(), &ap)

	exp := time.Now().UTC().Add(time.Hour)
	if err := server.vault.PutConnectorGrant(t.Context(), "conn-gm-send", "", "google_workspace", secrets.OAuthTokenBundle{
		AccessToken: token, ExpiresAt: exp, Scopes: []string{"https://www.googleapis.com/auth/gmail.send"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := storage.PutConnectorGrant(t.Context(), store.ConnectorGrant{
		ID: "gm-send", Provider: "google_workspace", GrantType: store.GrantTeam,
		AuthURL: "https://accounts.google.com/o/oauth2/v2/auth", TokenURL: "https://oauth2.googleapis.com/token",
		ClientID: "cid", CredentialID: "conn-gm-send",
		RequestedScopes: []string{"https://www.googleapis.com/auth/gmail.send"},
		GrantedScopes:   []string{"https://www.googleapis.com/auth/gmail.send"},
		Status:          store.ConnectorConnected, ExpiresAt: &exp,
	}); err != nil {
		t.Fatal(err)
	}

	waitApproval := func() store.ApprovalRecord {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			res := call(ap.Key, "GET", "/api/v1/approvals?status=PENDING", "", 200)
			var list []store.ApprovalRecord
			_ = json.Unmarshal(res.Body.Bytes(), &list)
			if len(list) > 0 {
				return list[0]
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatal("timed out waiting for pending approval")
		return store.ApprovalRecord{}
	}
	waitRun := func(runID string) store.RunDetail {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			r := call("owner-key", "GET", "/api/v1/executions/"+runID, "", 200)
			var d store.RunDetail
			_ = json.Unmarshal(r.Body.Bytes(), &d)
			if d.Status != store.RunQueued && d.Status != store.RunRunning {
				return d
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatal("timed out waiting for run")
		return store.RunDetail{}
	}

	// 1. Rejected send NEVER calls Gmail HTTP endpoint.
	wfBody := fmt.Sprintf(`{"id":"wf-gm-api","name":"Send Report","tasks":[{"id":"sn","name":"gmail.send","requiresApproval":true,"input":{"connectorId":"gm-send","to":["lead@company.test"],"subject":"Q4 Report","body":"Summary attached","baseUrl":%q},"options":{"action":{"category":"message","idempotencyKey":"q4-mail-1"}}}]}`, srv.URL)
	call("owner-key", "POST", "/api/v1/workflows", wfBody, 201)
	r1 := call("owner-key", "POST", "/api/v1/workflows/wf-gm-api/execute", "", 202)
	var s1 struct{ RunID string `json:"runId"` }
	_ = json.Unmarshal(r1.Body.Bytes(), &s1)
	pend1 := waitApproval()
	if pend1.Destination != "gmail:lead@company.test" || !strings.Contains(pend1.Preview, "Q4 Report") || strings.Contains(pend1.Preview, token) {
		t.Fatalf("unexpected gmail approval preview: %+v", pend1)
	}
	call(ap.Key, "POST", "/api/v1/workflows/wf-gm-api/tasks/sn/reject", fmt.Sprintf(`{"approvalId":%q,"reason":"wrong audience"}`, pend1.ID), 200)
	d1 := waitRun(s1.RunID)
	if d1.Status == store.RunCompleted || sendCalls.Load() != 0 {
		t.Fatalf("rejected send must not execute: status=%s calls=%d", d1.Status, sendCalls.Load())
	}

	// 2. Approved send executes once; duplicate rerun with same idempotencyKey sends ZERO extra times.
	r2 := call("owner-key", "POST", "/api/v1/workflows/wf-gm-api/execute", "", 202)
	var s2 struct{ RunID string `json:"runId"` }
	_ = json.Unmarshal(r2.Body.Bytes(), &s2)
	pend2 := waitApproval()
	call(ap.Key, "POST", "/api/v1/workflows/wf-gm-api/tasks/sn/approve", fmt.Sprintf(`{"approvalId":%q,"reason":"approved"}`, pend2.ID), 200)
	if d2 := waitRun(s2.RunID); d2.Status != store.RunCompleted || sendCalls.Load() != 1 {
		t.Fatalf("expected COMPLETED with 1 send, got status=%s calls=%d err=%s", d2.Status, sendCalls.Load(), d2.Error)
	}
	r3 := call("owner-key", "POST", "/api/v1/workflows/wf-gm-api/execute", "", 202)
	var s3 struct{ RunID string `json:"runId"` }
	_ = json.Unmarshal(r3.Body.Bytes(), &s3)
	pend3 := waitApproval()
	call(ap.Key, "POST", "/api/v1/workflows/wf-gm-api/tasks/sn/approve", fmt.Sprintf(`{"approvalId":%q,"reason":"dup"}`, pend3.ID), 200)
	if d3 := waitRun(s3.RunID); d3.Status != store.RunCompleted || sendCalls.Load() != 1 {
		t.Fatalf("duplicate retry double-sent email: status=%s calls=%d", d3.Status, sendCalls.Load())
	}

	// 3. HTTP 500 on gmail.send records UNCERTAIN visible via GET /api/v1/effects?status=UNCERTAIN.
	fail500.Store(1)
	wfUnc := fmt.Sprintf(`{"id":"wf-gm-unc","name":"Uncertain Send","tasks":[{"id":"sn","name":"gmail.send","input":{"connectorId":"gm-send","to":["lead@company.test"],"subject":"Retry","body":"Hi","baseUrl":%q},"options":{"action":{"category":"message","idempotencyKey":"unc-mail-1"}}}]}`, srv.URL)
	call("owner-key", "POST", "/api/v1/workflows", wfUnc, 201)
	ru := call("owner-key", "POST", "/api/v1/workflows/wf-gm-unc/execute", "", 202)
	var su struct{ RunID string `json:"runId"` }
	_ = json.Unmarshal(ru.Body.Bytes(), &su)
	if du := waitRun(su.RunID); du.Status != store.RunFailed {
		t.Fatalf("expected FAILED on uncertain HTTP 500 send, got %s", du.Status)
	}
	effRes := call(ap.Key, "GET", "/api/v1/effects?status=UNCERTAIN", "", 200)
	if !strings.Contains(effRes.Body.String(), `"UNCERTAIN"`) || !strings.Contains(effRes.Body.String(), `"gmail:lead@company.test"`) {
		t.Fatalf("expected UNCERTAIN gmail effect in ledger, got %s", effRes.Body)
	}
}

