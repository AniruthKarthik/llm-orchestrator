package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/secrets"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func TestSecurityMatrixAndEdgeCasesPhaseU(t *testing.T) {
	srv, st := testServer(t)
	srv.apiKey = "owner-u-audit"
	if err := srv.EnableVault(testVaultKey(t)); err != nil {
		t.Fatal(err)
	}
	trigKeys, err := ParseWorkflowTriggerKeys(`{"wf-u":"trigger-u-audit-secret-value-00000000"}`, srv.apiKey)
	if err != nil {
		t.Fatal(err)
	}
	srv.SetWorkflowTriggerKeys(trigKeys)
	h := srv.Routes()

	send := func(key, method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://example.test"+path, strings.NewReader(body))
		r.Header.Set("Origin", "http://example.test")
		r.Header.Set("Content-Type", "application/json")
		if key != "" {
			r.Header.Set("Authorization", "Bearer "+key)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	issue := func(id, role string) string {
		w := send(srv.apiKey, "POST", "/api/v1/members", `{"id":"`+id+`","role":"`+role+`","kind":"user"}`)
		var out struct{ Key string }
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return out.Key
	}

	reader := issue("rd-u", "reader")
	operator := issue("op-u", "operator")
	approver := issue("ap-u", "approver")

	wRec := send(srv.apiKey, "POST", "/api/v1/workers", `{"id":"wk-u","actionType":"remote.u"}`)
	var wk struct {
		WorkerKey string `json:"workerKey"`
	}
	_ = json.Unmarshal(wRec.Body.Bytes(), &wk)

	// --- U01 edge cases ---
	// Unregistered provider and self-dependency rejected by /workflows/validate.
	if w := send(srv.apiKey, "POST", "/api/v1/workflows/validate", `{"name":"Bad","tasks":[{"id":"a","name":"A","provider":"missing-prov","model":"m"}]}`); w.Code != 400 {
		t.Fatalf("expected 400 for unregistered provider, got %d %s", w.Code, w.Body)
	}
	if w := send(srv.apiKey, "POST", "/api/v1/workflows/validate", `{"name":"Self","tasks":[{"id":"a","name":"A","dependencies":["a"]}]}`); w.Code != 400 {
		t.Fatalf("expected 400 for self-dependency, got %d %s", w.Code, w.Body)
	}
	// Paused trigger & wrong-scope secret reported ok:false in dry-run test.
	send(srv.apiKey, "POST", "/api/v1/workflows", `{"id":"wf-trg-u","name":"Target","tasks":[{"id":"t1","name":"file.create","input":{"name":"x.txt","mediaType":"text/plain","content":"ok"}}]}`)
	send(srv.apiKey, "POST", "/api/v1/triggers", `{"id":"trg-paused","source":"webhook","workflowId":"wf-trg-u","secretRef":"sec-wrong","enabled":false}`)
	_ = srv.vault.Put(context.Background(), "sec-wrong", secrets.Scope{
		AgentID: "connector:trigger:other-trigger", Provider: "webhook", Action: "connector.client",
	}, "wrong-scope-secret", time.Now().UTC().Add(time.Hour))
	wDry := send(srv.apiKey, "POST", "/api/v1/triggers/trg-paused/test", `{}`)
	if wDry.Code != 200 || !strings.Contains(wDry.Body.String(), `"ok":false`) || !strings.Contains(wDry.Body.String(), "paused") || !strings.Contains(wDry.Body.String(), "scoped incorrectly") {
		t.Fatalf("expected paused + wrong-scope failure checks, got %d %s", wDry.Code, wDry.Body)
	}

	// --- U02 edge cases ---
	// Draft export rejected; tampered bundle import rejected; packaging workflow with inline secret rejected.
	send(srv.apiKey, "POST", "/api/v1/workflows", `{"id":"wf-secret","name":"Leaky","tasks":[{"id":"t1","name":"S","input":{"note":"Bearer abcdefghijklmnop"}}]}`)
	if w := send(srv.apiKey, "POST", "/api/v1/templates/package", `{"id":"leaky-tpl","name":"Leaky","workflowId":"wf-secret"}`); w.Code != 400 {
		t.Fatalf("expected 400 packaging secret, got %d %s", w.Code, w.Body)
	}
	draftSpec := core.WorkflowTemplateSpec{
		ID: "u-tpl", Name: "U Template",
		RequiredConnections: []core.TemplateConnectionRequirement{{Alias: "drive", Provider: "google_workspace", Scopes: []string{"drive.readonly"}}},
		Workflow: core.TemplateWorkflowDef{
			Name:  "U WF",
			Tasks: []core.TemplateTaskDef{{ID: "t1", Name: "file.create", ConnectionAlias: "drive", Input: map[string]any{"name": "out.txt", "mediaType": "text/plain", "content": "hi"}}},
		},
	}
	rawDraft, _ := json.Marshal(draftSpec)
	send(srv.apiKey, "POST", "/api/v1/templates", string(rawDraft))
	if w := send(srv.apiKey, "GET", "/api/v1/templates/u-tpl/versions/1/export", ""); w.Code != 400 {
		t.Fatalf("expected 400 exporting draft, got %d %s", w.Code, w.Body)
	}
	if w := send(srv.apiKey, "POST", "/api/v1/templates/import", `{"format":"orch.template/v1","id":"u-tpl","version":1,"status":"PUBLISHED","checksum":"deadbeef","spec":`+string(rawDraft)+`}`); w.Code != 400 {
		t.Fatalf("expected 400 for tampered checksum import, got %d %s", w.Code, w.Body)
	}
	send(srv.apiKey, "POST", "/api/v1/templates/u-tpl/versions/1/publish", "")

	// Expired & cross-member delegated connectors rejected on instantiate (with exact error checks).
	past := time.Now().UTC().Add(-time.Hour)
	expGrant, err := st.PutConnectorGrant(context.Background(), store.ConnectorGrant{
		ID: "conn-exp", Provider: "google_workspace", GrantType: store.GrantTeam,
		AuthURL: "https://a.example/auth", TokenURL: "https://a.example/token", ClientID: "c",
		RequestedScopes: []string{"drive.readonly"}, GrantedScopes: []string{"drive.readonly"},
		Status: store.ConnectorConnected, ExpiresAt: &past,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.vault.PutConnectorGrant(context.Background(), expGrant.CredentialID, "", "google_workspace", secrets.OAuthTokenBundle{
		AccessToken: "tok-exp", Scopes: []string{"drive.readonly"}, ExpiresAt: past,
	}); err != nil {
		t.Fatal(err)
	}
	if w := send(operator, "POST", "/api/v1/templates/u-tpl/instantiate", `{"workflowId":"wf-exp","connectionBindings":{"drive":"conn-exp"}}`); w.Code != 400 || !strings.Contains(w.Body.String(), "EXPIRED") {
		t.Fatalf("expected 400 EXPIRED for expired connector, got %d %s", w.Code, w.Body)
	}
	future := time.Now().UTC().Add(time.Hour)
	_, _ = st.PutConnectorGrant(context.Background(), store.ConnectorGrant{
		ID: "conn-deleg", Provider: "google_workspace", GrantType: store.GrantDelegatedUser, OwnerMemberID: "someone-else",
		AuthURL: "https://a.example/auth", TokenURL: "https://a.example/token", ClientID: "c",
		RequestedScopes: []string{"drive.readonly"}, GrantedScopes: []string{"drive.readonly"},
		Status: store.ConnectorConnected, ExpiresAt: &future,
	})
	if w := send(operator, "POST", "/api/v1/templates/u-tpl/instantiate", `{"workflowId":"wf-del","connectionBindings":{"drive":"conn-deleg"}}`); w.Code != 400 || !strings.Contains(w.Body.String(), "not authorized") {
		t.Fatalf("expected 400 not authorized for delegated connector belonging to another member, got %d %s", w.Code, w.Body)
	}

	// Valid instantiate (backed by a real Vault token bundle) -> force upgrade on pinned instance.
	okGrant, err := st.PutConnectorGrant(context.Background(), store.ConnectorGrant{
		ID: "conn-ok", Provider: "google_workspace", GrantType: store.GrantTeam,
		AuthURL: "https://a.example/auth", TokenURL: "https://a.example/token", ClientID: "c",
		RequestedScopes: []string{"drive.readonly"}, GrantedScopes: []string{"drive.readonly"},
		Status: store.ConnectorConnected, ExpiresAt: &future,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.vault.PutConnectorGrant(context.Background(), okGrant.CredentialID, "", "google_workspace", secrets.OAuthTokenBundle{
		AccessToken: "tok-ok", Scopes: []string{"drive.readonly"}, ExpiresAt: future,
	}); err != nil {
		t.Fatal(err)
	}
	instW := send(operator, "POST", "/api/v1/templates/u-tpl/instantiate", `{"workflowId":"wf-pin-force","connectionBindings":{"drive":"conn-ok"},"pinned":true}`)
	if instW.Code != 201 {
		t.Fatalf("expected 201 instantiate conn-ok, got %d %s", instW.Code, instW.Body)
	}
	var instOut struct {
		Instance store.TemplateInstance `json:"instance"`
	}
	_ = json.Unmarshal(instW.Body.Bytes(), &instOut)
	if w := send(operator, "POST", "/api/v1/template-instances/"+instOut.Instance.ID+"/upgrade", `{"targetVersion":1,"force":true}`); w.Code != 200 {
		t.Fatalf("expected 200 force upgrade, got %d %s", w.Code, w.Body)
	}

	// --- U03 edge cases: chat mode, cross-app isolation, allowArtifacts/Files=false, token rotation, file revocation ---
	pubA := send(srv.apiKey, "POST", "/api/v1/published-apps", `{"slug":"app-a","title":"App A","mode":"chat","templateInstanceId":"`+instOut.Instance.ID+`","allowedOutputs":["file"],"allowArtifacts":false,"allowFiles":false}`)
	if pubA.Code != 201 {
		t.Fatalf("publish app-a: %d %s", pubA.Code, pubA.Body)
	}
	var resA struct {
		AppToken string `json:"appToken"`
	}
	_ = json.Unmarshal(pubA.Body.Bytes(), &resA)

	// Second app B for cross-app isolation.
	instBW := send(operator, "POST", "/api/v1/templates/u-tpl/instantiate", `{"workflowId":"wf-app-b","connectionBindings":{"drive":"conn-ok"},"pinned":true}`)
	if instBW.Code != 201 {
		t.Fatalf("expected 201 instantiate wf-app-b, got %d %s", instBW.Code, instBW.Body)
	}
	var instB struct{ Instance store.TemplateInstance }
	_ = json.Unmarshal(instBW.Body.Bytes(), &instB)
	pubB := send(srv.apiKey, "POST", "/api/v1/published-apps", `{"slug":"app-b","title":"App B","mode":"form","templateInstanceId":"`+instB.Instance.ID+`","allowedOutputs":["file"]}`)
	var resB struct {
		AppToken string `json:"appToken"`
	}
	_ = json.Unmarshal(pubB.Body.Bytes(), &resB)

	// Form mode rejects free-form goal; chat mode accepts goal.
	if w := send(resB.AppToken, "POST", "/api/v1/apps/app-b/runs", `{"goal":"not allowed on form"}`); w.Code != 400 {
		t.Fatalf("expected 400 for goal in form mode, got %d %s", w.Code, w.Body)
	}
	runAW := send(resA.AppToken, "POST", "/api/v1/apps/app-a/runs", `{"goal":"chat hello"}`)
	if runAW.Code != 202 {
		t.Fatalf("chat run failed: %d %s", runAW.Code, runAW.Body)
	}
	var runA struct{ RunID string }
	_ = json.Unmarshal(runAW.Body.Bytes(), &runA)

	// Cross-app token rejected.
	if w := send(resB.AppToken, "GET", "/api/v1/apps/app-a", ""); w.Code != 401 {
		t.Fatalf("expected 401 cross-app view access, got %d", w.Code)
	}
	if w := send(resB.AppToken, "GET", "/api/v1/apps/app-a/runs/"+runA.RunID, ""); w.Code != 401 {
		t.Fatalf("expected 401 cross-app run access, got %d", w.Code)
	}

	// Wait for runA completion and verify allowArtifacts=false & allowFiles=false enforce 403 on direct download.
	deadline := time.Now().Add(5 * time.Second)
	var detailA struct {
		Status  string           `json:"status"`
		Outputs []map[string]any `json:"outputs"`
	}
	for time.Now().Before(deadline) {
		w := send(resA.AppToken, "GET", "/api/v1/apps/app-a/runs/"+runA.RunID, "")
		_ = json.Unmarshal(w.Body.Bytes(), &detailA)
		if detailA.Status == "COMPLETED" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if detailA.Status != "COMPLETED" || len(detailA.Outputs) == 0 {
		t.Fatalf("expected runA completed with output, got %+v", detailA)
	}
	artID, _ := detailA.Outputs[0]["artifactId"].(string)
	if w := send(resA.AppToken, "GET", "/api/v1/apps/app-a/runs/"+runA.RunID+"/artifacts/"+artID, ""); w.Code != 403 {
		t.Fatalf("expected 403 artifact download when allowArtifacts=false, got %d %s", w.Code, w.Body)
	}
	if w := send(resA.AppToken, "GET", "/api/v1/apps/app-a/runs/"+runA.RunID+"/files/any/versions/1", ""); w.Code != 403 {
		t.Fatalf("expected 403 file download when allowFiles=false, got %d %s", w.Code, w.Body)
	}

	// Revoking F05 file hides it from app-b run detail and returns 404 on direct download.
	runBW := send(resB.AppToken, "POST", "/api/v1/apps/app-b/runs", `{"inputs":{}}`)
	var runB struct{ RunID string }
	_ = json.Unmarshal(runBW.Body.Bytes(), &runB)
	var detailB struct {
		Status string `json:"status"`
		Files  []struct {
			ID          string `json:"id"`
			DownloadURL string `json:"downloadUrl"`
		} `json:"files"`
	}
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		w := send(resB.AppToken, "GET", "/api/v1/apps/app-b/runs/"+runB.RunID, "")
		_ = json.Unmarshal(w.Body.Bytes(), &detailB)
		if detailB.Status == "COMPLETED" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if len(detailB.Files) != 1 {
		t.Fatalf("expected 1 file on app-b run, got %+v", detailB)
	}
	_ = st.RevokeFile(context.Background(), detailB.Files[0].ID)
	if w := send(resB.AppToken, "GET", detailB.Files[0].DownloadURL, ""); w.Code != 404 {
		t.Fatalf("expected 404 for revoked file download, got %d %s", w.Code, w.Body)
	}

	// Rotating token invalidates old token immediately.
	rotW := send(srv.apiKey, "POST", "/api/v1/published-apps", `{"slug":"app-a","title":"App A","mode":"chat","templateInstanceId":"`+instOut.Instance.ID+`","rotateToken":true}`)
	var rotRes struct {
		AppToken string `json:"appToken"`
	}
	_ = json.Unmarshal(rotW.Body.Bytes(), &rotRes)
	if w := send(resA.AppToken, "GET", "/api/v1/apps/app-a", ""); w.Code != 401 {
		t.Fatalf("expected 401 for rotated-out old token, got %d", w.Code)
	}
	if w := send(rotRes.AppToken, "GET", "/api/v1/apps/app-a", ""); w.Code != 200 {
		t.Fatalf("expected 200 for rotated new token, got %d", w.Code)
	}

	// POST /api/v1/session rejects app token.
	if w := send(rotRes.AppToken, "POST", "/api/v1/session", `{"apiKey":"`+rotRes.AppToken+`"}`); w.Code != 403 {
		t.Fatalf("expected 403 for app token on POST /session, got %d %s", w.Code, w.Body)
	}

	// --- Comprehensive security matrix across U01-U03 operator endpoints ---
	protected := [][2]string{
		{"POST", "/api/v1/workflows/validate"},
		{"POST", "/api/v1/triggers/trg-paused/test"},
		{"GET", "/api/v1/templates"},
		{"POST", "/api/v1/templates"},
		{"POST", "/api/v1/templates/package"},
		{"POST", "/api/v1/templates/import"},
		{"GET", "/api/v1/template-instances"},
		{"GET", "/api/v1/published-apps"},
		{"POST", "/api/v1/published-apps"},
		{"POST", "/api/v1/published-apps/app-a/rollback"},
		{"POST", "/api/v1/published-apps/app-a/revoke"},
	}
	for _, rt := range protected {
		if code := send("", rt[0], rt[1], `{}`).Code; code != 401 {
			t.Errorf("unauth %s %s got %d want 401", rt[0], rt[1], code)
		}
		if code := send(wk.WorkerKey, rt[0], rt[1], `{}`).Code; code != 403 {
			t.Errorf("worker %s %s got %d want 403", rt[0], rt[1], code)
		}
		if code := send("trigger-u-audit-secret-value-00000000", rt[0], rt[1], `{}`).Code; code != 403 {
			t.Errorf("trigger %s %s got %d want 403", rt[0], rt[1], code)
		}
		if code := send(rotRes.AppToken, rt[0], rt[1], `{}`).Code; code != 403 {
			t.Errorf("app %s %s got %d want 403", rt[0], rt[1], code)
		}
	}
	for _, tc := range []struct {
		key, method, path string
		want              int
	}{
		{reader, "POST", "/api/v1/published-apps/app-a/rollback", 403},
		{reader, "POST", "/api/v1/published-apps/app-a/revoke", 403},
		{approver, "POST", "/api/v1/published-apps", 403},
		{operator, "POST", "/api/v1/published-apps", 403},
		{operator, "POST", "/api/v1/published-apps/app-a/rollback", 403},
	} {
		if code := send(tc.key, tc.method, tc.path, `{}`).Code; code != tc.want {
			t.Errorf("%s %s got %d want %d", tc.method, tc.path, code, tc.want)
		}
	}
}
