package executor

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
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

func TestGoogleDocsCreateReadEditExportConflictAndIdempotency(t *testing.T) {
	var createCalls, editCalls, failMode atomic.Int32
	const token = "gws-docs-access-secret-456"
	var currentRev atomic.Value
	currentRev.Store("rev-1")
	docContent := "Quarterly Ops Summary v2\n"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch failMode.Load() {
		case 1:
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":"conflict"}`))
			return
		case 2:
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"boom"}`))
			return
		case 3:
			_, _ = w.Write([]byte(`{"echo":"` + token + `"}`))
			return
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/documents":
			createCalls.Add(1)
			_, _ = w.Write([]byte(`{"documentId":"doc-1","title":"Ops Summary","revisionId":"rev-1"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/documents/doc-1":
			_, _ = w.Write([]byte(`{"documentId":"doc-1","title":"Ops Summary","revisionId":"rev-2","body":{"content":[{"paragraph":{"elements":[{"textRun":{"content":"Quarterly Ops Summary v2\n"}}]}}]}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/documents/doc-1:batchUpdate":
			var req struct {
				WriteControl struct {
					RequiredRevisionID string `json:"requiredRevisionId"`
				} `json:"writeControl"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.WriteControl.RequiredRevisionID != "" && req.WriteControl.RequiredRevisionID != currentRev.Load().(string) {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"status":"FAILED_PRECONDITION","message":"The requiredRevisionId does not match the current revision"}}`))
				return
			}
			editCalls.Add(1)
			currentRev.Store("rev-2")
			_, _ = w.Write([]byte(`{"documentId":"doc-1","writeControl":{"requiredRevisionId":"rev-2"}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/drive/v3/files/doc-1/export":
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte(docContent))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	ctx := t.Context()
	s := store.NewMemoryStore()
	master := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{17}, 32))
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
	seedConn("docs-ro", store.GrantTeam, "", []string{docsReadScope})
	seedConn("docs-rw", store.GrantTeam, "", []string{docsWriteScope})
	seedConn("docs-alice", store.GrantDelegatedUser, "alice", []string{docsWriteScope})

	exec := NewExecutor(NewWorkerRegistry(), agents.NewAgentRegistry(), core.NewMemoryRegistry(), core.NewToolRegistry(), core.NewToolPolicy(), events.NewEventBus(32), s)
	exec.SetConnectorTokenResolver(vault)

	// 1. Full workflow: create -> edit (rev-1 -> rev-2) -> read -> export to F05 handle -> second task consumes handle via file.read.
	cr := core.NewTask("cr", "wf-doc-pipe", "docs.create", "", map[string]any{"connectorId": "docs-rw", "title": "Ops Summary", "baseUrl": srv.URL}, nil)
	ed := core.NewTask("ed", "wf-doc-pipe", "docs.edit", "", map[string]any{"connectorId": "docs-rw", "documentId": "doc-1", "requiredRevisionId": "rev-1", "insertText": "Quarterly Ops Summary v2", "baseUrl": srv.URL}, []string{"cr"})
	rd := core.NewTask("rd", "wf-doc-pipe", "docs.read", "", map[string]any{"connectorId": "docs-ro", "documentId": "doc-1", "baseUrl": srv.URL}, []string{"ed"})
	ex := core.NewTask("ex", "wf-doc-pipe", "docs.export", "", map[string]any{"connectorId": "docs-ro", "documentId": "doc-1", "mimeType": "text/plain", "targetFileId": "doc-exp-1", "baseUrl": srv.URL, "driveBaseUrl": srv.URL}, []string{"rd"})
	consume := core.NewTask("use", "wf-doc-pipe", "file.read", "", map[string]any{"file": map[string]any{"workspaceId": s.WorkspaceID(), "id": "doc-exp-1", "version": 1}}, []string{"ex"})

	if err := exec.Execute(ctx, testWorkflow(t, "wf-doc-pipe", cr, ed, rd, ex, consume)); err != nil {
		t.Fatalf("docs pipeline failed: %v", err)
	}
	if !strings.Contains(rd.GetOutput()["text"].(string), "Quarterly Ops Summary v2") {
		t.Fatalf("docs.read text mismatch: %+v", rd.GetOutput())
	}
	if consume.GetOutput()["content"] != docContent {
		t.Fatalf("downstream file.read did not consume exported doc: %+v", consume.GetOutput())
	}

	// 2. Concurrent edit conflict: stale requiredRevisionId="rev-1" against current "rev-2" returns ErrConflict.
	staleEdit := core.NewTask("se", "wf-doc-stale", "docs.edit", "", map[string]any{
		"connectorId": "docs-rw", "documentId": "doc-1", "requiredRevisionId": "rev-1", "insertText": "stale", "baseUrl": srv.URL,
	}, nil)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-doc-stale", staleEdit)); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("expected ErrConflict on stale requiredRevisionId, got %v", err)
	}

	// 3. Duplicate durable retry of docs.edit sends ONLY 1 batchUpdate.
	currentRev.Store("rev-2")
	editCalls.Store(0)
	makeEdit := func() *core.Task {
		tk := core.NewTask("ed", "wf-doc-idem", "docs.edit", "", map[string]any{
			"connectorId": "docs-rw", "documentId": "doc-1", "requiredRevisionId": "rev-2", "insertText": "append once", "baseUrl": srv.URL,
		}, nil)
		tk.Options = &core.ExecutionOptions{Action: &core.ActionPolicy{Category: "file", IdempotencyKey: "docs-edit-v2"}}
		return tk
	}
	for _, rid := range []string{"run-ed-1", "run-ed-2"} {
		wf := testWorkflow(t, "wf-doc-idem", makeEdit())
		res, err := exec.Reserve(ctx, wf.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := res.PrepareRun(ctx, rid, wf); err != nil {
			res.Release()
			t.Fatal(err)
		}
		if err := res.Execute(wf); err != nil {
			res.Release()
			t.Fatalf("%s failed: %v", rid, err)
		}
		res.Release()
	}
	if editCalls.Load() != 1 {
		t.Fatalf("expected 1 docs.edit batchUpdate across duplicate retries, got %d", editCalls.Load())
	}

	// 4. Readonly scope cannot create or edit; delegated-user grant denied to bob.
	if err := exec.Execute(ctx, testWorkflow(t, "wf-ro-cr", core.NewTask("c", "wf-ro-cr", "docs.create", "", map[string]any{"connectorId": "docs-ro", "title": "Nope", "baseUrl": srv.URL}, nil))); err == nil {
		t.Fatal("readonly must not create doc")
	}
	if err := exec.Execute(WithActor(ctx, "bob"), testWorkflow(t, "wf-doc-bob", core.NewTask("e", "wf-doc-bob", "docs.read", "", map[string]any{"connectorId": "docs-alice", "documentId": "doc-1", "baseUrl": srv.URL}, nil))); err == nil {
		t.Fatal("bob must not access alice delegated docs grant")
	}

	// 5. HTTP 409 -> ErrConflict, HTTP 500 -> UNCERTAIN, secret echo sanitized.
	failMode.Store(1)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-409", core.NewTask("e", "wf-409", "docs.edit", "", map[string]any{"connectorId": "docs-rw", "documentId": "doc-1", "insertText": "x", "baseUrl": srv.URL}, nil))); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("expected ErrConflict on HTTP 409, got %v", err)
	}
	failMode.Store(2)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-500", core.NewTask("e", "wf-500", "docs.edit", "", map[string]any{"connectorId": "docs-rw", "documentId": "doc-1", "insertText": "x", "baseUrl": srv.URL}, nil))); !errors.Is(err, store.ErrEffectUncertain) && !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatalf("expected UNCERTAIN on HTTP 500, got %v", err)
	}
	failMode.Store(3)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-echo", core.NewTask("e", "wf-echo", "docs.edit", "", map[string]any{"connectorId": "docs-rw", "documentId": "doc-1", "insertText": "x", "baseUrl": srv.URL}, nil))); err == nil || strings.Contains(err.Error(), token) {
		t.Fatalf("expected sanitized secret-echo error, got %v", err)
	}
	if createCalls.Load() != 1 {
		t.Fatalf("expected 1 create call, got %d", createCalls.Load())
	}
}

