package executor

import (
	"bytes"
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/agents"
	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/secrets"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func TestGoogleDriveSearchMkdirUploadDownloadPartialAndConflicts(t *testing.T) {
	var uploadCalls, failMode atomic.Int32
	var lastUploadBody atomic.Value
	const token = "gws-drive-access-secret-xyz"
	fileBytes := []byte("hello google drive artifact")
	sum := md5.Sum(fileBytes)
	validMD5 := hex.EncodeToString(sum[:])

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch failMode.Load() {
		case 1:
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":"forbidden"}`))
			return
		case 2:
			w.WriteHeader(http.StatusPreconditionFailed)
			_, _ = w.Write([]byte(`{"error":"etag mismatch"}`))
			return
		case 3:
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"boom"}`))
			return
		case 4:
			_, _ = w.Write([]byte(`{"echo":"` + token + `"}`))
			return
		}

		// Search returns the opaque cursor only when the partial fields request asks for it.
		if r.Method == http.MethodGet && r.URL.Path == "/drive/v3/files" {
			q := r.URL.Query()
			if q.Get("pageToken") == "second+/==" {
				_, _ = w.Write([]byte(`{"files":[{"id":"drv-2","name":"other-report.txt","mimeType":"text/plain"}]}`))
				return
			}
			if strings.Contains(q.Get("fields"), "nextPageToken") {
				_, _ = w.Write([]byte(`{"nextPageToken":"second+/==","files":[{"id":"drv-1","name":"report.txt","mimeType":"text/plain"}]}`))
				return
			}
			_, _ = w.Write([]byte(`{"files":[{"id":"drv-1","name":"report.txt","mimeType":"text/plain"}]}`))
			return
		}
		// Mkdir
		if r.Method == http.MethodPost && r.URL.Path == "/drive/v3/files" {
			_, _ = w.Write([]byte(`{"id":"fld-1","name":"Reports","mimeType":"application/vnd.google-apps.folder"}`))
			return
		}
		// Upload (create or patch)
		if (r.Method == http.MethodPost || r.Method == http.MethodPatch) && strings.HasPrefix(r.URL.Path, "/upload/drive/v3/files") {
			uploadCalls.Add(1)
			b, _ := io.ReadAll(r.Body)
			lastUploadBody.Store(string(b))
			_, _ = w.Write([]byte(`{"id":"drv-up-1","name":"notes.txt","mimeType":"text/plain"}`))
			return
		}
		// Download metadata
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/drive/v3/files/") && r.URL.Query().Get("alt") != "media" {
			switch r.URL.Path {
			case "/drive/v3/files/drv-bad-size":
				_, _ = fmt.Fprintf(w, `{"id":"drv-bad-size","name":"partial.txt","mimeType":"text/plain","size":"%d"}`, len(fileBytes)+50)
			case "/drive/v3/files/drv-bad-md5":
				_, _ = fmt.Fprintf(w, `{"id":"drv-bad-md5","name":"corrupt.txt","mimeType":"text/plain","size":"%d","md5Checksum":"00000000000000000000000000000000"}`, len(fileBytes))
			default:
				_, _ = fmt.Fprintf(w, `{"id":"drv-1","name":"report.txt","mimeType":"text/plain","size":"%d","md5Checksum":%q}`, len(fileBytes), validMD5)
			}
			return
		}
		// Download bytes
		if r.Method == http.MethodGet && r.URL.Query().Get("alt") == "media" {
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write(fileBytes)
			return
		}
		// Delete
		if r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/drive/v3/files/") {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	ctx := t.Context()
	s := store.NewMemoryStore()
	master := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{11}, 32))
	vault, err := secrets.NewVault(s, master)
	if err != nil {
		t.Fatal(err)
	}
	exp := time.Now().UTC().Add(time.Hour)
	seedConn := func(id, grantType, owner string, scopes []string) {
		credID := "conn-" + id
		if err := vault.PutConnectorGrant(ctx, credID, owner, "google_workspace", secrets.OAuthTokenBundle{
			AccessToken: token, ExpiresAt: exp, Scopes: scopes,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.PutConnectorGrant(ctx, store.ConnectorGrant{
			ID: id, Provider: "google_workspace", GrantType: grantType, OwnerMemberID: owner,
			AuthURL: "https://accounts.google.com/o/oauth2/v2/auth", TokenURL: "https://oauth2.googleapis.com/token",
			ClientID: "cid", CredentialID: credID, RequestedScopes: scopes, GrantedScopes: scopes,
			Status: store.ConnectorConnected, ExpiresAt: &exp,
		}); err != nil {
			t.Fatal(err)
		}
	}
	seedConn("drv-ro", store.GrantTeam, "", []string{driveReadScope})
	seedConn("drv-rw", store.GrantTeam, "", []string{driveFileScope})
	seedConn("drv-alice", store.GrantDelegatedUser, "alice", []string{driveFileScope})

	exec := NewExecutor(NewWorkerRegistry(), agents.NewAgentRegistry(), core.NewMemoryRegistry(), core.NewToolRegistry(), core.NewToolPolicy(), events.NewEventBus(32), s)
	exec.SetConnectorTokenResolver(vault)

	// 1. Search succeeds with readonly scope.
	srch := core.NewTask("s", "wf-srch", "drive.search", "", map[string]any{"connectorId": "drv-ro", "query": "name contains 'report'", "baseUrl": srv.URL}, nil)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-srch", srch)); err != nil {
		t.Fatalf("drive.search failed: %v", err)
	}
	if srch.GetOutput()["count"] != 1 {
		t.Fatalf("unexpected search output: %+v", srch.GetOutput())
	}

	cursor, _ := srch.GetOutput()["nextPageToken"].(string)
	if cursor != "second+/==" {
		t.Fatalf("first page did not return its continuation: %+v", srch.GetOutput())
	}
	follow := core.NewTask("s", "wf-srch-next", "drive.search", "", map[string]any{
		"connectorId": "drv-ro", "query": "name contains 'report'", "pageToken": cursor, "baseUrl": srv.URL,
	}, nil)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-srch-next", follow)); err != nil {
		t.Fatalf("continuation failed: %v", err)
	}
	files, _ := follow.GetOutput()["files"].([]any)
	if len(files) != 1 || files[0].(map[string]any)["id"] != "drv-2" || follow.GetOutput()["nextPageToken"] != nil {
		t.Fatalf("unexpected final page: %+v", follow.GetOutput())
	}

	// 2. Readonly scope cannot mkdir; write scope can.
	roMk := core.NewTask("m", "wf-ro-mk", "drive.mkdir", "", map[string]any{"connectorId": "drv-ro", "name": "Reports", "baseUrl": srv.URL}, nil)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-ro-mk", roMk)); err == nil {
		t.Fatal("readonly grant must not mkdir")
	}
	rwMk := core.NewTask("m", "wf-rw-mk", "drive.mkdir", "", map[string]any{"connectorId": "drv-rw", "name": "Reports", "baseUrl": srv.URL}, nil)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-rw-mk", rwMk)); err != nil || rwMk.GetOutput()["id"] != "fld-1" {
		t.Fatalf("drive.mkdir failed: %v (%+v)", err, rwMk.GetOutput())
	}

	// 3. Upload workspace F05 file handle & verify duplicate retry uploads only once.
	srcFile, err := s.PutFile(ctx, store.FileRecord{
		Handle: core.FileHandle{WorkspaceID: s.WorkspaceID(), ID: "f-src"},
		Name:   "notes.txt", MediaType: "text/plain", CreatedBy: "owner",
		ExpiresAt: time.Now().UTC().Add(24 * time.Hour), Data: []byte("upload-payload-bytes"),
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	makeUpload := func() *core.Task {
		tk := core.NewTask("up", "wf-up", "drive.upload", "", map[string]any{
			"connectorId": "drv-rw", "parentId": "fld-1", "file": srcFile.Handle, "baseUrl": srv.URL,
		}, nil)
		tk.Options = &core.ExecutionOptions{Action: &core.ActionPolicy{Category: "file", IdempotencyKey: "drv-up-notes-v1"}}
		return tk
	}
	for _, runID := range []string{"run-up-1", "run-up-2"} {
		wf := testWorkflow(t, "wf-up", makeUpload())
		res, err := exec.Reserve(ctx, wf.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := res.PrepareRun(ctx, runID, wf); err != nil {
			res.Release()
			t.Fatal(err)
		}
		if err := res.Execute(wf); err != nil {
			res.Release()
			t.Fatalf("%s failed: %v", runID, err)
		}
		res.Release()
	}
	if uploadCalls.Load() != 1 || !strings.Contains(lastUploadBody.Load().(string), "upload-payload-bytes") {
		t.Fatalf("expected 1 multipart upload containing payload bytes, got calls=%d", uploadCalls.Load())
	}

	// 4. Download valid Drive file into F05 workspace handle & verify bytes.
	dl := core.NewTask("dl", "wf-dl", "drive.download", "", map[string]any{
		"connectorId": "drv-ro", "driveFileId": "drv-1", "targetFileId": "f-dl", "baseUrl": srv.URL,
	}, nil)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-dl", dl)); err != nil {
		t.Fatalf("drive.download failed: %v", err)
	}
	var dlHandle core.FileHandle
	rawH, _ := json.Marshal(dl.GetOutput()["handle"])
	_ = json.Unmarshal(rawH, &dlHandle)
	gotFile, err := s.ReadFile(ctx, dlHandle)
	if err != nil || !bytes.Equal(gotFile.Data, fileBytes) {
		t.Fatalf("downloaded file mismatch: err=%v data=%q", err, gotFile.Data)
	}

	// 5. Partial transfer (declared size mismatch) and checksum corruption do NOT publish incomplete file.
	for _, bad := range []struct{ id, target string }{{"drv-bad-size", "f-partial"}, {"drv-bad-md5", "f-corrupt"}} {
		tk := core.NewTask("bad", "wf-"+bad.id, "drive.download", "", map[string]any{
			"connectorId": "drv-ro", "driveFileId": bad.id, "targetFileId": bad.target, "baseUrl": srv.URL,
		}, nil)
		if err := exec.Execute(ctx, testWorkflow(t, "wf-"+bad.id, tk)); err == nil {
			t.Fatalf("expected error on %s", bad.id)
		}
		if _, err := s.ReadFile(ctx, core.FileHandle{WorkspaceID: s.WorkspaceID(), ID: bad.target, Version: 1}); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("incomplete file %s must not be published, err=%v", bad.target, err)
		}
	}

	// 6. Download revision conflict (expectedVersion=0 against existing v1) returns ErrConflict.
	dlConflict := core.NewTask("dlc", "wf-dlc", "drive.download", "", map[string]any{
		"connectorId": "drv-ro", "driveFileId": "drv-1", "targetFileId": "f-dl", "expectedVersion": 0, "baseUrl": srv.URL,
	}, nil)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-dlc", dlConflict)); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("expected ErrConflict on stale expectedVersion, got %v", err)
	}

	// 7. Delegated-user isolation.
	bobDl := core.NewTask("bdl", "wf-bob", "drive.download", "", map[string]any{
		"connectorId": "drv-alice", "driveFileId": "drv-1", "baseUrl": srv.URL,
	}, nil)
	if err := exec.Execute(WithActor(ctx, "bob"), testWorkflow(t, "wf-bob", bobDl)); err == nil {
		t.Fatal("bob must not use alice delegated drive grant")
	}

	// 8. Permission removal (403), upload conflict (412), HTTP 500 -> UNCERTAIN, secret echo -> sanitized UNCERTAIN.
	failMode.Store(1)
	permTask := core.NewTask("p", "wf-403", "drive.search", "", map[string]any{"connectorId": "drv-ro", "baseUrl": srv.URL}, nil)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-403", permTask)); err == nil || !strings.Contains(err.Error(), "permission") {
		t.Fatalf("expected clear permission-removed error on 403, got %v", err)
	}
	failMode.Store(2)
	confTask := core.NewTask("c", "wf-412", "drive.upload", "", map[string]any{
		"connectorId": "drv-rw", "driveFileId": "drv-1", "expectedEtag": "etag-old", "file": srcFile.Handle, "baseUrl": srv.URL,
	}, nil)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-412", confTask)); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("expected ErrConflict on HTTP 412, got %v", err)
	}
	failMode.Store(3)
	uncTask := core.NewTask("u", "wf-500", "drive.mkdir", "", map[string]any{"connectorId": "drv-rw", "name": "Temp", "baseUrl": srv.URL}, nil)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-500", uncTask)); !errors.Is(err, store.ErrEffectUncertain) && !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatalf("expected ErrOutcomeUncertain on HTTP 500, got %v", err)
	}
	failMode.Store(4)
	echoTask := core.NewTask("e", "wf-echo", "drive.mkdir", "", map[string]any{"connectorId": "drv-rw", "name": "Echo", "baseUrl": srv.URL}, nil)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-echo", echoTask)); err == nil || strings.Contains(err.Error(), token) {
		t.Fatalf("expected sanitized secret-echo error, got %v", err)
	}
}
