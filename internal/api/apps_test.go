package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func appDo(t *testing.T, h http.Handler, method, path, token string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, "http://example.test"+path, &buf)
	req.Header.Set("Origin", "http://example.test")
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

func TestU03PublishedAppIsolationPolicyOutputsArtifactsAndRollback(t *testing.T) {
	srv, st := testServer(t)
	srv.apiKey = "owner-u03"
	h := srv.Routes()

	// Reader member for RBAC check.
	rr := appDo(t, h, http.MethodPost, "/api/v1/members", srv.apiKey, map[string]any{"id": "rd-u03", "role": "reader", "kind": "user"})
	if rr.Code != http.StatusCreated {
		t.Fatalf("create reader: %d %s", rr.Code, rr.Body.String())
	}
	var rd struct{ Key string }
	_ = json.Unmarshal(rr.Body.Bytes(), &rd)

	// Save & publish template v1 with inputSchema and file.create task.
	spec := core.WorkflowTemplateSpec{
		ID:          "brief-tpl",
		Name:        "Weekly Brief",
		InputSchema: core.FieldSchema{"topic": {Type: "string", Required: true}},
		Workflow: core.TemplateWorkflowDef{
			Name: "Brief WF",
			Tasks: []core.TemplateTaskDef{
				{ID: "t1", Name: "file.create", Input: map[string]any{"name": "brief.txt", "mediaType": "text/plain", "content": "hello world"}},
			},
		},
	}
	if r := appDo(t, h, http.MethodPost, "/api/v1/templates", srv.apiKey, spec); r.Code != http.StatusCreated {
		t.Fatalf("save tpl: %d %s", r.Code, r.Body.String())
	}
	if r := appDo(t, h, http.MethodPost, "/api/v1/templates/brief-tpl/versions/1/publish", srv.apiKey, nil); r.Code != http.StatusOK {
		t.Fatalf("publish tpl: %d %s", r.Code, r.Body.String())
	}

	// Unpinned instance rejected when publishing app.
	rr = appDo(t, h, http.MethodPost, "/api/v1/templates/brief-tpl/instantiate", srv.apiKey, map[string]any{"workflowId": "wf-unpinned", "pinned": false})
	if rr.Code != http.StatusCreated {
		t.Fatalf("instantiate unpinned: %d %s", rr.Code, rr.Body.String())
	}
	var unpinnedResp struct{ Instance store.TemplateInstance }
	_ = json.Unmarshal(rr.Body.Bytes(), &unpinnedResp)
	if r := appDo(t, h, http.MethodPost, "/api/v1/published-apps", srv.apiKey, map[string]any{
		"slug": "bad-unpinned", "title": "Bad", "mode": "form", "templateInstanceId": unpinnedResp.Instance.ID,
	}); r.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unpinned instance, got %d %s", r.Code, r.Body.String())
	}

	// Pinned instance succeeds.
	rr = appDo(t, h, http.MethodPost, "/api/v1/templates/brief-tpl/instantiate", srv.apiKey, map[string]any{"workflowId": "wf-pinned", "pinned": true})
	var pinnedResp struct{ Instance store.TemplateInstance }
	_ = json.Unmarshal(rr.Body.Bytes(), &pinnedResp)

	// Extra allowedInput not declared in template inputSchema rejected.
	if r := appDo(t, h, http.MethodPost, "/api/v1/published-apps", srv.apiKey, map[string]any{
		"slug": "bad-input", "title": "Bad", "mode": "form", "templateInstanceId": pinnedResp.Instance.ID,
		"allowedInputs": core.FieldSchema{"rogue": {Type: "string"}},
	}); r.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for undeclared allowedInput, got %d %s", r.Code, r.Body.String())
	}

	// Reader denied publishing app.
	if r := appDo(t, h, http.MethodPost, "/api/v1/published-apps", rd.Key, map[string]any{
		"slug": "brief-app", "title": "Brief App", "mode": "form", "templateInstanceId": pinnedResp.Instance.ID,
	}); r.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for reader publish, got %d", r.Code)
	}

	// Publish v1 (form) backed by pinned instance.
	rr = appDo(t, h, http.MethodPost, "/api/v1/published-apps", srv.apiKey, map[string]any{
		"slug":               "brief-app",
		"title":              "Brief App",
		"mode":               "form",
		"templateInstanceId": pinnedResp.Instance.ID,
		"allowedOutputs":     []string{"summary", "file"},
	})
	if rr.Code != http.StatusCreated {
		t.Fatalf("publish app v1: %d %s", rr.Code, rr.Body.String())
	}
	var pubResp struct {
		App      store.PublishedApp `json:"app"`
		AppToken string             `json:"appToken"`
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &pubResp)
	if !strings.HasPrefix(pubResp.AppToken, "app_") {
		t.Fatalf("expected app_ token, got %q", pubResp.AppToken)
	}

	// Ensure GET /published-apps never exposes tokenDigest.
	listResp := appDo(t, h, http.MethodGet, "/api/v1/published-apps", srv.apiKey, nil)
	if strings.Contains(listResp.Body.String(), "tokenDigest") || strings.Contains(listResp.Body.String(), pubResp.AppToken) {
		t.Fatalf("app token or digest leaked in listing: %s", listResp.Body.String())
	}

	// STRICT BOUNDARY: app token MUST be blocked from ALL operator endpoints!
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/session"},
		{http.MethodGet, "/api/v1/workflows"},
		{http.MethodGet, "/api/v1/executions"},
		{http.MethodGet, "/api/v1/files"},
		{http.MethodGet, "/api/v1/agents"},
		{http.MethodGet, "/api/v1/templates"},
		{http.MethodGet, "/api/v1/members"},
	} {
		r := appDo(t, h, tc.method, tc.path, pubResp.AppToken, nil)
		if r.Code != http.StatusForbidden {
			t.Fatalf("expected 403 blocking app token from %s %s, got %d %s", tc.method, tc.path, r.Code, r.Body.String())
		}
	}
	// Wrong token rejected on app view.
	if r := appDo(t, h, http.MethodGet, "/api/v1/apps/brief-app", "app_wrong-token", nil); r.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for wrong app token, got %d", r.Code)
	}
	// Valid token reads app view metadata.
	if r := appDo(t, h, http.MethodGet, "/api/v1/apps/brief-app", pubResp.AppToken, nil); r.Code != http.StatusOK {
		t.Fatalf("expected 200 on app view, got %d %s", r.Code, r.Body.String())
	}

	// Invalid inputs rejected (missing required & unknown extra).
	if r := appDo(t, h, http.MethodPost, "/api/v1/apps/brief-app/runs", pubResp.AppToken, map[string]any{"inputs": map[string]any{}}); r.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 missing required input, got %d", r.Code)
	}
	if r := appDo(t, h, http.MethodPost, "/api/v1/apps/brief-app/runs", pubResp.AppToken, map[string]any{"inputs": map[string]any{"topic": "Q4", "extra": "nope"}}); r.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 extra input, got %d", r.Code)
	}

	// Seed an unrelated operator file that the app must NEVER download.
	otherFile, err := st.PutFile(context.Background(), store.FileRecord{
		Handle: core.FileHandle{ID: "secret-doc", WorkspaceID: st.WorkspaceID()},
		Name:   "secret.txt", MediaType: "text/plain", Data: []byte("TOP SECRET"), CreatedBy: "owner", ExpiresAt: time.Now().Add(time.Hour),
	}, 0)
	if err != nil {
		t.Fatal(err)
	}

	// Submit valid app run and wait for completion.
	rr = appDo(t, h, http.MethodPost, "/api/v1/apps/brief-app/runs", pubResp.AppToken, map[string]any{"inputs": map[string]any{"topic": "Q4 Revenue"}})
	if rr.Code != http.StatusAccepted {
		t.Fatalf("start app run: %d %s", rr.Code, rr.Body.String())
	}
	var startResp struct{ RunID string }
	_ = json.Unmarshal(rr.Body.Bytes(), &startResp)

	// Wait briefly for file.create task to complete.
	var detail struct {
		Status    string           `json:"status"`
		Outputs   []map[string]any `json:"outputs"`
		Artifacts []struct {
			ID          string `json:"id"`
			DownloadURL string `json:"downloadUrl"`
		} `json:"artifacts"`
		Files []struct {
			ID          string `json:"id"`
			Version     int    `json:"version"`
			DownloadURL string `json:"downloadUrl"`
		} `json:"files"`
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		r := appDo(t, h, http.MethodGet, "/api/v1/apps/brief-app/runs/"+startResp.RunID, pubResp.AppToken, nil)
		if r.Code == http.StatusOK {
			_ = json.Unmarshal(r.Body.Bytes(), &detail)
			if detail.Status == "COMPLETED" {
				break
			}
		}
		time.Sleep(30 * time.Millisecond)
	}
	if detail.Status != "COMPLETED" {
		t.Fatalf("expected app run COMPLETED, got %+v", detail)
	}

	// Verify output policy filtering strips secret/internal/non-allowlisted fields and redacts bearer tokens.
	filteredLeaky, keepLeaky := filterArtifactForApp(store.ArtifactRecord{
		ID: "art-leaky", WorkflowID: "wf-pinned", TaskID: "t1", Name: "internal", Type: "JSON",
		Data: map[string]any{
			"summary":       "OK Bearer super-secret-tok",
			"apiKey":        "sk-1234567890abcdef",
			"system_prompt": "do not leak",
			"internalNote":  "blocked-by-allowlist",
		},
	}, []string{"summary", "file"})
	if !keepLeaky {
		t.Fatal("expected allowlisted summary artifact to be kept")
	}
	rawLeaky, _ := json.Marshal(filteredLeaky)
	bodyStr := string(rawLeaky)
	for _, forbidden := range []string{"super-secret-tok", "sk-1234567890abcdef", "do not leak", "blocked-by-allowlist"} {
		if strings.Contains(bodyStr, forbidden) {
			t.Fatalf("policy failed to strip %q from app output: %s", forbidden, bodyStr)
		}
	}
	if !strings.Contains(bodyStr, "[REDACTED]") {
		t.Fatalf("expected bearer token redaction in summary, got %s", bodyStr)
	}
	// JSON-string-encoded artifact containing a file handle is extracted cleanly.
	jsonHandles := make(map[string]core.FileHandle)
	collectArtifactFileHandles(`{"file":{"id":"f-str","version":2,"workspaceId":"default"}}`, "default", jsonHandles)
	if _, ok := jsonHandles["f-str@2"]; !ok {
		t.Fatalf("expected JSON-string file handle extraction, got %+v", jsonHandles)
	}

	// App downloads its OWN referenced file (200, nosniff, sandbox CSP).
	if len(detail.Files) != 1 {
		t.Fatalf("expected 1 run-scoped file handle, got %+v", detail.Files)
	}
	fResp := appDo(t, h, http.MethodGet, detail.Files[0].DownloadURL, pubResp.AppToken, nil)
	if fResp.Code != http.StatusOK || fResp.Header().Get("X-Content-Type-Options") != "nosniff" || fResp.Header().Get("Content-Security-Policy") != "sandbox" {
		t.Fatalf("unexpected file download response: %d headers=%v body=%s", fResp.Code, fResp.Header(), fResp.Body.String())
	}
	if fResp.Body.String() != "hello world" {
		t.Fatalf("unexpected file bytes: %q", fResp.Body.String())
	}

	// App CANNOT download unrelated workspace file.
	if r := appDo(t, h, http.MethodGet, "/api/v1/apps/brief-app/runs/"+startResp.RunID+"/files/"+otherFile.Handle.ID+"/versions/1", pubResp.AppToken, nil); r.Code != http.StatusForbidden {
		t.Fatalf("expected 403 downloading unrelated workspace file, got %d %s", r.Code, r.Body.String())
	}

	// App CANNOT view an unrelated operator run.
	if r := appDo(t, h, http.MethodGet, "/api/v1/apps/brief-app/runs/nonexistent-op-run", pubResp.AppToken, nil); r.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for foreign run, got %d", r.Code)
	}

	// File visibility must also respect the release's output field filter.
	allowFalse := false
	rr = appDo(t, h, http.MethodPost, "/api/v1/published-apps", srv.apiKey, map[string]any{
		"slug": "brief-app", "title": "Brief App v2", "mode": "report",
		"templateInstanceId": pinnedResp.Instance.ID, "allowArtifacts": allowFalse, "allowedOutputs": []string{"name"},
	})
	if rr.Code != http.StatusCreated {
		t.Fatalf("publish v2: %d %s", rr.Code, rr.Body.String())
	}
	rr = appDo(t, h, http.MethodPost, "/api/v1/apps/brief-app/runs", pubResp.AppToken, map[string]any{"inputs": map[string]any{"topic": "Filtered report"}})
	if rr.Code != http.StatusAccepted {
		t.Fatalf("start v2 run: %d %s", rr.Code, rr.Body.String())
	}
	var filteredRun struct{ RunID string }
	if err := json.Unmarshal(rr.Body.Bytes(), &filteredRun); err != nil {
		t.Fatal(err)
	}
	wait, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := srv.executor.Wait(wait); err != nil {
		t.Fatal(err)
	}
	filteredPath := "/api/v1/apps/brief-app/runs/" + filteredRun.RunID
	filteredResponse := appDo(t, h, http.MethodGet, filteredPath, pubResp.AppToken, nil)
	var filteredDetail struct {
		Files  []any
		Status string
	}
	if err := json.Unmarshal(filteredResponse.Body.Bytes(), &filteredDetail); err != nil {
		t.Fatal(err)
	}
	if filteredResponse.Code != http.StatusOK || filteredDetail.Status != "COMPLETED" || len(filteredDetail.Files) != 0 {
		t.Fatalf("filtered-out file handles must not appear in v2: %s", filteredResponse.Body)
	}
	persisted, err := st.GetRun(wait, filteredRun.RunID)
	if err != nil || len(persisted.Artifacts) != 1 {
		t.Fatalf("input fixture produced no file output: %v", err)
	}
	handles := make(map[string]core.FileHandle)
	collectArtifactFileHandles(persisted.Artifacts[0].Data, st.WorkspaceID(), handles)
	if len(handles) != 1 {
		t.Fatalf("expected one underlying file handle: %v", handles)
	}
	for _, handle := range handles {
		path := fmt.Sprintf("%s/files/%s/versions/%d", filteredPath, handle.ID, handle.Version)
		if response := appDo(t, h, http.MethodGet, path, pubResp.AppToken, nil); response.Code != http.StatusForbidden {
			t.Fatalf("filtered-out file remained downloadable: %d", response.Code)
		}
	}
	rr = appDo(t, h, http.MethodPost, "/api/v1/published-apps/brief-app/rollback", srv.apiKey, map[string]any{})
	if rr.Code != http.StatusOK {
		t.Fatalf("rollback: %d %s", rr.Code, rr.Body.String())
	}
	var rolled store.PublishedApp
	_ = json.Unmarshal(rr.Body.Bytes(), &rolled)
	if rolled.ActiveVersion != 1 {
		t.Fatalf("expected rollback to v1, got %+v", rolled)
	}

	// Revoking the app blocks further app-user access immediately.
	if r := appDo(t, h, http.MethodPost, "/api/v1/published-apps/brief-app/revoke", srv.apiKey, nil); r.Code != http.StatusOK {
		t.Fatalf("revoke: %d %s", r.Code, r.Body.String())
	}
	if r := appDo(t, h, http.MethodGet, "/api/v1/apps/brief-app", pubResp.AppToken, nil); r.Code != http.StatusForbidden {
		t.Fatalf("expected 403 after app revoke, got %d", r.Code)
	}
}
