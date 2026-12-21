package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/secrets"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func TestConnectorRefreshDoesNotResurrectRevokedGrant(t *testing.T) {
	ctx := t.Context()
	db := store.NewMemoryStore()
	srv := newTestServer(t, db)
	srv.apiKey = strings.Repeat("o", 32)
	if err := srv.EnableVault(testVaultKey(t)); err != nil {
		t.Fatal(err)
	}
	h := srv.Routes()

	revokeStarted := make(chan struct{})
	revokeDone := make(chan struct{})
	tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// While the OAuth refresh HTTP call is in-flight, revoke the grant.
		close(revokeStarted)
		<-revokeDone
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "at-after-revoke",
			"refresh_token": "rt-after-revoke",
			"expires_in":    3600,
			"scope":         "drive.readonly",
		})
	}))
	defer tokenSrv.Close()

	if err := srv.vault.PutConnectorGrant(ctx, "cred-g-race", "team", "google_workspace", secrets.OAuthTokenBundle{
		AccessToken: "at-initial", RefreshToken: "rt-initial", ExpiresAt: time.Now().Add(time.Hour), Scopes: []string{"drive.readonly"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.PutConnectorGrant(ctx, store.ConnectorGrant{
		ID: "g-race", Provider: "google_workspace", GrantType: store.GrantTeam, OwnerMemberID: "team",
		AuthURL: tokenSrv.URL + "/auth", TokenURL: tokenSrv.URL + "/token",
		ClientID: "cid", CredentialID: "cred-g-race", RequestedScopes: []string{"drive.readonly"},
		GrantedScopes: []string{"drive.readonly"}, Status: store.ConnectorConnected,
	}); err != nil {
		t.Fatal(err)
	}

	go func() {
		<-revokeStarted
		req := httptest.NewRequest(http.MethodPost, "http://example.test/api/v1/connectors/g-race/revoke", bytes.NewReader(nil))
		req.Header.Set("Authorization", "Bearer "+srv.apiKey)
		req.Header.Set("Origin", "http://example.test")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		close(revokeDone)
	}()

	req := httptest.NewRequest(http.MethodPost, "http://example.test/api/v1/connectors/g-race/refresh", bytes.NewReader(nil))
	req.Header.Set("Authorization", "Bearer "+srv.apiKey)
	req.Header.Set("Origin", "http://example.test")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict when grant revoked during refresh, got %d: %s", rec.Code, rec.Body.String())
	}

	g, err := db.GetConnectorGrant(ctx, "g-race")
	if err != nil || g.Status != store.ConnectorRevoked {
		t.Fatalf("revoked grant was resurrected by refresh: %+v (%v)", g, err)
	}
	if _, err := srv.vault.ResolveConnectorGrant(ctx, "cred-g-race", "team", "google_workspace"); err == nil {
		t.Fatal("revoked credential was restored into vault by in-flight refresh")
	}
}

func TestAppExecutesPinnedTemplateEvenIfWorkflowMutated(t *testing.T) {
	srv, st := testServer(t)
	srv.apiKey = "owner-pin-test"
	h := srv.Routes()

	spec := core.WorkflowTemplateSpec{
		ID:          "pin-tpl",
		Name:        "Pinned Template",
		InputSchema: core.FieldSchema{"note": {Type: "string", Required: true}},
		Workflow: core.TemplateWorkflowDef{
			Name: "Pin WF",
			Tasks: []core.TemplateTaskDef{
				{ID: "t1", Name: "file.create", Input: map[string]any{"name": "pinned.txt", "mediaType": "text/plain", "content": "IMMUTABLE_V1"}},
			},
		},
	}
	if r := appDo(t, h, http.MethodPost, "/api/v1/templates", srv.apiKey, spec); r.Code != http.StatusCreated {
		t.Fatalf("save tpl: %d %s", r.Code, r.Body.String())
	}
	if r := appDo(t, h, http.MethodPost, "/api/v1/templates/pin-tpl/versions/1/publish", srv.apiKey, nil); r.Code != http.StatusOK {
		t.Fatalf("publish tpl: %d %s", r.Code, r.Body.String())
	}
	instResp := appDo(t, h, http.MethodPost, "/api/v1/templates/pin-tpl/instantiate", srv.apiKey, map[string]any{"workflowId": "wf-pin-target", "pinned": true})
	var instOut struct{ Instance store.TemplateInstance }
	_ = json.Unmarshal(instResp.Body.Bytes(), &instOut)
	pubResp := appDo(t, h, http.MethodPost, "/api/v1/published-apps", srv.apiKey, map[string]any{
		"slug": "pinned-app", "title": "Pinned App", "mode": "form", "templateInstanceId": instOut.Instance.ID, "allowedOutputs": []string{"file"},
	})
	if pubResp.Code != http.StatusCreated {
		t.Fatalf("publish app: %d %s", pubResp.Code, pubResp.Body.String())
	}
	var pubOut struct{ AppToken string `json:"appToken"` }
	_ = json.Unmarshal(pubResp.Body.Bytes(), &pubOut)

	// Mutate the backing operator workflow directly in place!
	if r := appDo(t, h, http.MethodPut, "/api/v1/workflows/wf-pin-target", srv.apiKey, map[string]any{
		"name": "Tampered",
		"tasks": []map[string]any{
			{"id": "t1", "name": "file.create", "input": map[string]any{"name": "tampered.txt", "mediaType": "text/plain", "content": "TAMPERED_CONTENT"}},
		},
	}); r.Code != http.StatusOK {
		t.Fatalf("tamper workflow: %d %s", r.Code, r.Body.String())
	}

	// Execute published app: it MUST still produce IMMUTABLE_V1 from the pinned template snapshot!
	runResp := appDo(t, h, http.MethodPost, "/api/v1/apps/pinned-app/runs", pubOut.AppToken, map[string]any{"inputs": map[string]any{"note": "check"}})
	if runResp.Code != http.StatusAccepted {
		t.Fatalf("start app run: %d %s", runResp.Code, runResp.Body.String())
	}
	var runOut struct{ RunID string `json:"runId"` }
	_ = json.Unmarshal(runResp.Body.Bytes(), &runOut)
	detail := waitForRunTerminal(t, st, runOut.RunID, 5*time.Second)
	if detail.Status != store.RunCompleted {
		t.Fatalf("expected COMPLETED, got %+v", detail)
	}
	rawArtifacts, _ := json.Marshal(detail.Artifacts)
	var handles = make(map[string]core.FileHandle)
	collectArtifactFileHandles(string(rawArtifacts), st.WorkspaceID(), handles)
	if len(handles) != 1 {
		t.Fatalf("expected 1 file handle from pinned template run, got %+v", handles)
	}
	for _, fh := range handles {
		f, err := st.ReadFile(t.Context(), fh)
		if err != nil || string(f.Data) != "IMMUTABLE_V1" {
			t.Fatalf("app executed mutated workflow instead of pinned template! data=%q err=%v", string(f.Data), err)
		}
	}
}
