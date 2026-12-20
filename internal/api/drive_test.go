package api

import (
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/secrets"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func TestGoogleDriveApprovalUploadAndDownloadViaFilesAPI(t *testing.T) {
	var uploadCalls atomic.Int32
	const token = "gws-api-drive-token"
	payload := []byte("downloaded drive report body")
	sum := md5.Sum(payload)
	md5Hex := hex.EncodeToString(sum[:])

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/upload/drive/v3/files"):
			uploadCalls.Add(1)
			_, _ = w.Write([]byte(`{"id":"drv-up-9","name":"out.txt","mimeType":"text/plain"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/drive/v3/files/drv-dl-9" && r.URL.Query().Get("alt") != "media":
			_, _ = fmt.Fprintf(w, `{"id":"drv-dl-9","name":"report.txt","mimeType":"text/plain","size":"%d","md5Checksum":%q}`, len(payload), md5Hex)
		case r.Method == http.MethodGet && r.URL.Path == "/drive/v3/files/drv-dl-9" && r.URL.Query().Get("alt") == "media":
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write(payload)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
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

	apRes := call("owner-key", "POST", "/api/v1/members", `{"id":"ap-drv","role":"approver","kind":"user"}`, 201)
	var ap struct{ Key string }
	_ = json.Unmarshal(apRes.Body.Bytes(), &ap)

	exp := time.Now().UTC().Add(time.Hour)
	if err := server.vault.PutConnectorGrant(t.Context(), "conn-drv-rw", "", "google_workspace", secrets.OAuthTokenBundle{
		AccessToken: token, ExpiresAt: exp, Scopes: []string{"https://www.googleapis.com/auth/drive.file"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := storage.PutConnectorGrant(t.Context(), store.ConnectorGrant{
		ID: "drv-rw", Provider: "google_workspace", GrantType: store.GrantTeam,
		AuthURL: "https://accounts.google.com/o/oauth2/v2/auth", TokenURL: "https://oauth2.googleapis.com/token",
		ClientID: "cid", CredentialID: "conn-drv-rw",
		RequestedScopes: []string{"https://www.googleapis.com/auth/drive.file"},
		GrantedScopes:   []string{"https://www.googleapis.com/auth/drive.file"},
		Status:          store.ConnectorConnected, ExpiresAt: &exp,
	}); err != nil {
		t.Fatal(err)
	}

	srcFile, err := storage.PutFile(t.Context(), store.FileRecord{
		Handle: core.FileHandle{WorkspaceID: storage.WorkspaceID(), ID: "f-up"},
		Name: "out.txt", MediaType: "text/plain", CreatedBy: "owner",
		ExpiresAt: time.Now().UTC().Add(24 * time.Hour), Data: []byte("upload-me"),
	}, 0)
	if err != nil {
		t.Fatal(err)
	}

	// Upload gated by F06 approval; then download a Drive file into workspace F05 handle readable via Files API.
	wfBody := fmt.Sprintf(`{"id":"wf-drv","name":"Drive Pipe","tasks":[
		{"id":"up","name":"drive.upload","requiresApproval":true,"input":{"connectorId":"drv-rw","file":{"workspaceId":%q,"id":"f-up","version":%d},"baseUrl":%q},"options":{"action":{"category":"file","idempotencyKey":"drv-up-k1"}}},
		{"id":"dl","name":"drive.download","dependencies":["up"],"input":{"connectorId":"drv-rw","driveFileId":"drv-dl-9","targetFileId":"f-dl-api","baseUrl":%q}}
	]}`, srcFile.Handle.WorkspaceID, srcFile.Handle.Version, srv.URL, srv.URL)
	call("owner-key", "POST", "/api/v1/workflows", wfBody, 201)
	execRes := call("owner-key", "POST", "/api/v1/workflows/wf-drv/execute", "", 202)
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
	if len(pending) != 1 || strings.Contains(pending[0].Preview, token) || strings.Contains(pending[0].Preview, "upload-me") {
		t.Fatalf("unexpected drive upload preview: %+v", pending)
	}
	if uploadCalls.Load() != 0 {
		t.Fatal("drive.upload ran before approval")
	}
	call(ap.Key, "POST", "/api/v1/workflows/wf-drv/tasks/up/approve", fmt.Sprintf(`{"approvalId":%q,"reason":"ok"}`, pending[0].ID), 200)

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
	if detail.Status != store.RunCompleted || uploadCalls.Load() != 1 {
		t.Fatalf("expected COMPLETED with 1 upload, got status=%s calls=%d err=%s", detail.Status, uploadCalls.Load(), detail.Error)
	}
	dlRes := call("owner-key", "GET", "/api/v1/files/f-dl-api/versions/1", "", 200)
	if dlRes.Body.String() != string(payload) {
		t.Fatalf("downloaded file via API mismatch: %q", dlRes.Body.String())
	}
}

