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

func TestGoogleDocsApprovalGateAndEndToEndAPI(t *testing.T) {
	var editCalls atomic.Int32
	const token = "gws-api-docs-token"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, ":batchUpdate") {
			editCalls.Add(1)
			_, _ = w.Write([]byte(`{"documentId":"doc-1","replies":[{}]}`))
			return
		}
		if strings.HasSuffix(r.URL.Path, "/export") {
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("exported doc content"))
			return
		}
		_, _ = w.Write([]byte(`{"documentId":"doc-1","title":"Plan","revisionId":"rev-1"}`))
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

	apRes := call("owner-key", "POST", "/api/v1/members", `{"id":"ap-doc","role":"approver","kind":"user"}`, 201)
	var ap struct{ Key string }
	_ = json.Unmarshal(apRes.Body.Bytes(), &ap)

	exp := time.Now().UTC().Add(time.Hour)
	scopes := []string{"https://www.googleapis.com/auth/documents", "https://www.googleapis.com/auth/drive.readonly"}
	if err := server.vault.PutConnectorGrant(t.Context(), "conn-doc", "", "google_workspace", secrets.OAuthTokenBundle{
		AccessToken: token, ExpiresAt: exp, Scopes: scopes,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := storage.PutConnectorGrant(t.Context(), store.ConnectorGrant{
		ID: "doc-rw", Provider: "google_workspace", GrantType: store.GrantTeam,
		AuthURL: "https://accounts.google.com/o/oauth2/v2/auth", TokenURL: "https://oauth2.googleapis.com/token",
		ClientID: "cid", CredentialID: "conn-doc", RequestedScopes: scopes, GrantedScopes: scopes,
		Status: store.ConnectorConnected, ExpiresAt: &exp,
	}); err != nil {
		t.Fatal(err)
	}

	wfBody := fmt.Sprintf(`{"id":"wf-doc-api","name":"Edit Doc","tasks":[{"id":"e1","name":"docs.edit","requiresApproval":true,"input":{"connectorId":"doc-rw","documentId":"doc-1","requiredRevisionId":"rev-1","insertText":"Updated line","baseUrl":%q}}]}`, srv.URL)
	call("owner-key", "POST", "/api/v1/workflows", wfBody, 201)
	execRes := call("owner-key", "POST", "/api/v1/workflows/wf-doc-api/execute", "", 202)
	var started struct{ RunID string `json:"runId"` }
	_ = json.Unmarshal(execRes.Body.Bytes(), &started)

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
	if len(pending) != 1 || pending[0].Destination != "docs:doc-1" || strings.Contains(pending[0].Preview, token) {
		t.Fatalf("unexpected docs approval preview: %+v", pending)
	}
	if editCalls.Load() != 0 {
		t.Fatal("docs.edit executed before approval")
	}
	call(ap.Key, "POST", "/api/v1/workflows/wf-doc-api/tasks/e1/approve", fmt.Sprintf(`{"approvalId":%q}`, pending[0].ID), 200)
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		st := call("owner-key", "GET", "/api/v1/executions/"+started.RunID+"/status", "", 200)
		if strings.Contains(st.Body.String(), `"COMPLETED"`) {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if editCalls.Load() != 1 {
		t.Fatalf("expected 1 docs.edit call after approval, got %d", editCalls.Load())
	}
}

