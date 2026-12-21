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

func TestGoogleCalendarApprovalGateAndEndToEndAPI(t *testing.T) {
	var createCalls atomic.Int32
	const token = "gws-api-cal-token"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		createCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"evt-1","etag":"\"e1\"","summary":"Sync"}`))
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

	apRes := call("owner-key", "POST", "/api/v1/members", `{"id":"ap-cal","role":"approver","kind":"user"}`, 201)
	var ap struct{ Key string }
	_ = json.Unmarshal(apRes.Body.Bytes(), &ap)

	exp := time.Now().UTC().Add(time.Hour)
	scopes := []string{"https://www.googleapis.com/auth/calendar.events"}
	if err := server.vault.PutConnectorGrant(t.Context(), "conn-cal", "", "google_workspace", secrets.OAuthTokenBundle{
		AccessToken: token, ExpiresAt: exp, Scopes: scopes,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := storage.PutConnectorGrant(t.Context(), store.ConnectorGrant{
		ID: "cal-rw", Provider: "google_workspace", GrantType: store.GrantTeam,
		AuthURL: "https://accounts.google.com/o/oauth2/v2/auth", TokenURL: "https://oauth2.googleapis.com/token",
		ClientID: "cid", CredentialID: "conn-cal", RequestedScopes: scopes, GrantedScopes: scopes,
		Status: store.ConnectorConnected, ExpiresAt: &exp,
	}); err != nil {
		t.Fatal(err)
	}

	// proposeOnly=true completes without touching HTTP or waiting for approval.
	propBody := fmt.Sprintf(`{"id":"wf-cal-prop","name":"Propose","tasks":[{"id":"p1","name":"calendar.create","input":{"connectorId":"cal-rw","calendarId":"primary","summary":"Draft","start":"2026-12-22T10:00:00Z","end":"2026-12-22T11:00:00Z","timeZone":"UTC","proposeOnly":true,"baseUrl":%q}}]}`, srv.URL)
	call("owner-key", "POST", "/api/v1/workflows", propBody, 201)
	pExec := call("owner-key", "POST", "/api/v1/workflows/wf-cal-prop/execute", "", 202)
	var pStarted struct{ RunID string `json:"runId"` }
	_ = json.Unmarshal(pExec.Body.Bytes(), &pStarted)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(call("owner-key", "GET", "/api/v1/executions/"+pStarted.RunID+"/status", "", 200).Body.String(), `"COMPLETED"`) {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if createCalls.Load() != 0 {
		t.Fatal("proposeOnly calendar.create should not issue HTTP POST")
	}

	// Live calendar.create gates on approval preview with exact attendees/timeZone/sendUpdates.
	wfBody := fmt.Sprintf(`{"id":"wf-cal-live","name":"Book","tasks":[{"id":"c1","name":"calendar.create","requiresApproval":true,"input":{"connectorId":"cal-rw","calendarId":"primary","summary":"Review","start":"2026-12-22T10:00:00Z","end":"2026-12-22T11:00:00Z","timeZone":"America/New_York","attendees":["lead@example.test"],"sendUpdates":"none","baseUrl":%q}}]}`, srv.URL)
	call("owner-key", "POST", "/api/v1/workflows", wfBody, 201)
	execRes := call("owner-key", "POST", "/api/v1/workflows/wf-cal-live/execute", "", 202)
	var started struct{ RunID string `json:"runId"` }
	_ = json.Unmarshal(execRes.Body.Bytes(), &started)

	var pending []store.ApprovalRecord
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		res := call(ap.Key, "GET", "/api/v1/approvals?status=PENDING", "", 200)
		_ = json.Unmarshal(res.Body.Bytes(), &pending)
		if len(pending) > 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if len(pending) != 1 || pending[0].Destination != "calendar:primary" || !strings.Contains(pending[0].Preview, "America/New_York") || strings.Contains(pending[0].Preview, token) {
		t.Fatalf("unexpected calendar approval preview: %+v", pending)
	}
	call(ap.Key, "POST", "/api/v1/workflows/wf-cal-live/tasks/c1/approve", fmt.Sprintf(`{"approvalId":%q}`, pending[0].ID), 200)
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(call("owner-key", "GET", "/api/v1/executions/"+started.RunID+"/status", "", 200).Body.String(), `"COMPLETED"`) {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if createCalls.Load() != 1 {
		t.Fatalf("expected 1 calendar.create call after approval, got %d", createCalls.Load())
	}
}

