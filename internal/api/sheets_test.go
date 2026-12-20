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

func TestGoogleSheetsApprovalPreviewAndEndToEndAPI(t *testing.T) {
	var appendCalls atomic.Int32
	const token = "gws-api-sheets-token"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		appendCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"updates":{"updatedRange":"Sheet1!A2:B2","updatedRows":1}}`))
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

	apRes := call("owner-key", "POST", "/api/v1/members", `{"id":"ap-1","role":"approver","kind":"user"}`, 201)
	var ap struct{ Key string }
	_ = json.Unmarshal(apRes.Body.Bytes(), &ap)

	exp := time.Now().UTC().Add(time.Hour)
	if err := server.vault.PutConnectorGrant(t.Context(), "conn-sh-rw", "", "google_workspace", secrets.OAuthTokenBundle{
		AccessToken: token, ExpiresAt: exp, Scopes: []string{"https://www.googleapis.com/auth/spreadsheets"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := storage.PutConnectorGrant(t.Context(), store.ConnectorGrant{
		ID: "sh-rw", Provider: "google_workspace", GrantType: store.GrantTeam,
		AuthURL: "https://accounts.google.com/o/oauth2/v2/auth", TokenURL: "https://oauth2.googleapis.com/token",
		ClientID: "cid", CredentialID: "conn-sh-rw",
		RequestedScopes: []string{"https://www.googleapis.com/auth/spreadsheets"},
		GrantedScopes:   []string{"https://www.googleapis.com/auth/spreadsheets"},
		Status:          store.ConnectorConnected, ExpiresAt: &exp,
	}); err != nil {
		t.Fatal(err)
	}

	wfBody := fmt.Sprintf(`{"id":"wf-sh","name":"Append Row","tasks":[{"id":"ap","name":"sheets.append","requiresApproval":true,"input":{"connectorId":"sh-rw","spreadsheetId":"sheet_99","range":"Sheet1!A1:B1","values":[["widget",123]],"baseUrl":%q},"options":{"action":{"category":"record","idempotencyKey":"row-widget-123"}}}]}`, srv.URL)
	call("owner-key", "POST", "/api/v1/workflows", wfBody, 201)
	execRes := call("owner-key", "POST", "/api/v1/workflows/wf-sh/execute", "", 202)
	var started struct{ RunID string `json:"runId"` }
	_ = json.Unmarshal(execRes.Body.Bytes(), &started)

	// Wait for pending approval and inspect safe preview (no secret, exact Sheets destination).
	var pending []store.ApprovalRecord
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		res := call(ap.Key, "GET", "/api/v1/approvals?status=PENDING", "", 200)
		_ = json.Unmarshal(res.Body.Bytes(), &pending)
		if len(pending) > 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if len(pending) != 1 || pending[0].Destination != "sheets:sheet_99/Sheet1!A1:B1" || !strings.Contains(pending[0].Preview, "widget") || strings.Contains(pending[0].Preview, token) {
		t.Fatalf("unexpected sheets approval preview: %+v", pending)
	}
	if appendCalls.Load() != 0 {
		t.Fatal("sheets.append ran before approval")
	}

	call(ap.Key, "POST", "/api/v1/workflows/wf-sh/tasks/ap/approve", fmt.Sprintf(`{"approvalId":%q,"reason":"looks good"}`, pending[0].ID), 200)
	deadline = time.Now().Add(5 * time.Second)
	var detail store.RunDetail
	for time.Now().Before(deadline) {
		r := call("owner-key", "GET", "/api/v1/executions/"+started.RunID, "", 200)
		_ = json.Unmarshal(r.Body.Bytes(), &detail)
		if detail.Status != store.RunQueued && detail.Status != store.RunRunning {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if detail.Status != store.RunCompleted || appendCalls.Load() != 1 {
		t.Fatalf("expected COMPLETED with 1 append call, got status=%s calls=%d err=%s", detail.Status, appendCalls.Load(), detail.Error)
	}

	// Re-executing the same workflow with the same idempotencyKey returns cached effect without appending twice.
	execRes2 := call("owner-key", "POST", "/api/v1/workflows/wf-sh/execute", "", 202)
	_ = json.Unmarshal(execRes2.Body.Bytes(), &started)
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		res := call(ap.Key, "GET", "/api/v1/approvals?status=PENDING", "", 200)
		pending = nil
		_ = json.Unmarshal(res.Body.Bytes(), &pending)
		if len(pending) > 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	call(ap.Key, "POST", "/api/v1/workflows/wf-sh/tasks/ap/approve", fmt.Sprintf(`{"approvalId":%q,"reason":"retry"}`, pending[0].ID), 200)
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		r := call("owner-key", "GET", "/api/v1/executions/"+started.RunID, "", 200)
		_ = json.Unmarshal(r.Body.Bytes(), &detail)
		if detail.Status != store.RunQueued && detail.Status != store.RunRunning {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if detail.Status != store.RunCompleted || appendCalls.Load() != 1 {
		t.Fatalf("duplicate retry appended twice: status=%s calls=%d err=%s", detail.Status, appendCalls.Load(), detail.Error)
	}
}
