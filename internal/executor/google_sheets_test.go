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

func TestGoogleSheetsReadAnalyzeWriteScopesIdempotencyAndErrors(t *testing.T) {
	var appendCalls, updateCalls, failMode atomic.Int32
	const token = "gws-sheets-access-secret-123"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch failMode.Load() {
		case 1:
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"boom"}`))
			return
		case 2:
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":"forbidden"}`))
			return
		case 3:
			_, _ = w.Write([]byte(`{"echo":"` + token + `"}`))
			return
		}
		switch r.Method {
		case http.MethodGet:
			_, _ = w.Write([]byte(`{"range":"Sheet1!A1:C3","values":[["item","qty","paid"],["A",10,true],["B",20.5,false]]}`))
		case http.MethodPut:
			updateCalls.Add(1)
			_, _ = w.Write([]byte(`{"updatedRange":"Sheet1!A2:C2","updatedRows":1}`))
		case http.MethodPost:
			appendCalls.Add(1)
			_, _ = w.Write([]byte(`{"updates":{"updatedRange":"Sheet1!A4:C4","updatedRows":1}}`))
		}
	}))
	defer srv.Close()

	ctx := t.Context()
	s := store.NewMemoryStore()
	master := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{5}, 32))
	vault, err := secrets.NewVault(s, master)
	if err != nil {
		t.Fatal(err)
	}
	exp := time.Now().UTC().Add(time.Hour)
	seedConn := func(id, grantType, owner string, scopes []string) {
		t.Helper()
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

	seedConn("sheets-ro", store.GrantTeam, "", []string{sheetsReadScope})
	seedConn("sheets-rw", store.GrantTeam, "", []string{sheetsWriteScope})
	seedConn("sheets-alice", store.GrantDelegatedUser, "alice", []string{sheetsWriteScope})

	exec := NewExecutor(NewWorkerRegistry(), agents.NewAgentRegistry(), core.NewMemoryRegistry(), core.NewToolRegistry(), core.NewToolPolicy(), events.NewEventBus(32), s)
	exec.SetConnectorTokenResolver(vault)

	// 1. Read typed cells + header mapping + numeric analysis succeeds with readonly scope.
	readTask := core.NewTask("rd", "wf-sh-read", "sheets.read", "", map[string]any{
		"connectorId": "sheets-ro", "spreadsheetId": "sheet_123", "range": "Sheet1!A1:C3",
		"hasHeader": true, "analyze": true, "baseUrl": srv.URL,
	}, nil)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-sh-read", readTask)); err != nil {
		t.Fatalf("sheets.read failed: %v", err)
	}
	out := readTask.GetOutput()
	rows, ok := out["rows"].([]map[string]any)
	if !ok || len(rows) != 2 {
		t.Fatalf("expected 2 typed rows, got %+v", out)
	}
	analysisRaw, _ := json.Marshal(out["analysis"])
	if !strings.Contains(string(analysisRaw), `"sum":30.5`) || !strings.Contains(string(analysisRaw), `"avg":15.25`) {
		t.Fatalf("unexpected numeric analysis: %s", analysisRaw)
	}

	// 2. Readonly scope CANNOT update or append (zero HTTP write calls).
	roAppend := core.NewTask("ap", "wf-ro-ap", "sheets.append", "", map[string]any{
		"connectorId": "sheets-ro", "spreadsheetId": "sheet_123", "range": "Sheet1!A1:C1",
		"values": []any{[]any{"C", 5, true}}, "baseUrl": srv.URL,
	}, nil)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-ro-ap", roAppend)); err == nil || appendCalls.Load() != 0 {
		t.Fatalf("readonly grant must not append: err=%v calls=%d", err, appendCalls.Load())
	}

	// 3. Delegated-user grant denied to another member.
	bobRead := core.NewTask("rd", "wf-bob", "sheets.read", "", map[string]any{
		"connectorId": "sheets-alice", "spreadsheetId": "sheet_123", "range": "Sheet1!A1:C3", "baseUrl": srv.URL,
	}, nil)
	if err := exec.Execute(WithActor(ctx, "bob"), testWorkflow(t, "wf-bob", bobRead)); err == nil {
		t.Fatal("bob must not access alice delegated grant")
	}

	// 4. Update succeeds with write scope.
	updTask := core.NewTask("up", "wf-upd", "sheets.update", "", map[string]any{
		"connectorId": "sheets-rw", "spreadsheetId": "sheet_123", "range": "Sheet1!A2:C2",
		"values": []any{[]any{"A", 12, true}}, "baseUrl": srv.URL,
	}, nil)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-upd", updTask)); err != nil || updateCalls.Load() != 1 {
		t.Fatalf("sheets.update failed: err=%v calls=%d", err, updateCalls.Load())
	}

	// 5. Duplicate retries with same idempotencyKey in the same workflow append ONLY ONCE across two durable runs!
	makeAppend := func() *core.Task {
		tk := core.NewTask("ap", "wf-ap", "sheets.append", "", map[string]any{
			"connectorId": "sheets-rw", "spreadsheetId": "sheet_123", "range": "Sheet1!A1:C1",
			"values": []any{[]any{"INV-99", 42, true}}, "baseUrl": srv.URL,
		}, nil)
		tk.Options = &core.ExecutionOptions{Action: &core.ActionPolicy{Category: "record", IdempotencyKey: "sheets-inv-99"}}
		return tk
	}
	for _, runID := range []string{"run-ap-1", "run-ap-2"} {
		wf := testWorkflow(t, "wf-ap", makeAppend())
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
	if appendCalls.Load() != 1 {
		t.Fatalf("expected exactly 1 HTTP append for duplicate idempotencyKey, got %d", appendCalls.Load())
	}

	// 6. HTTP 500 -> UNCERTAIN; HTTP 403 -> FAILED (ErrNotApplied); secret echo -> UNCERTAIN without leaking token.
	failMode.Store(1)
	uTask := core.NewTask("ap500", "wf-500", "sheets.append", "", map[string]any{
		"connectorId": "sheets-rw", "spreadsheetId": "sheet_123", "range": "Sheet1!A1:C1",
		"values": []any{[]any{"ERR500", 1, false}}, "baseUrl": srv.URL,
	}, nil)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-500", uTask)); !errors.Is(err, store.ErrEffectUncertain) && !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatalf("expected UNCERTAIN on HTTP 500, got %v", err)
	}

	failMode.Store(2)
	fTask := core.NewTask("ap403", "wf-403", "sheets.append", "", map[string]any{
		"connectorId": "sheets-rw", "spreadsheetId": "sheet_123", "range": "Sheet1!A1:C1",
		"values": []any{[]any{"ERR403", 1, false}}, "baseUrl": srv.URL,
	}, nil)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-403", fTask)); !errors.Is(err, ErrNotApplied) {
		t.Fatalf("expected ErrNotApplied on HTTP 403, got %v", err)
	}

	failMode.Store(3)
	echoTask := core.NewTask("echo", "wf-echo", "sheets.append", "", map[string]any{
		"connectorId": "sheets-rw", "spreadsheetId": "sheet_123", "range": "Sheet1!A1:C1",
		"values": []any{[]any{"ECHO", 1, false}}, "baseUrl": srv.URL,
	}, nil)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-echo", echoTask)); err == nil || strings.Contains(err.Error(), token) {
		t.Fatalf("expected sanitized secret-echo error, got %v", err)
	}

	// 7. Approval preview redacts hyphenated api-key, private-key, and code_verifier.
	pvTask := core.NewTask("pv", "wf-pv", "custom.action", "", map[string]any{
		"x-api-key":     "hdr-secret-99",
		"private-key":   "pem-secret-99",
		"code_verifier": "pkce-secret-99",
		"safe":          "visible",
	}, nil)
	desc, err := exec.describeAction(ctx, nil, testWorkflow(t, "wf-pv", pvTask), pvTask, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"hdr-secret-99", "pem-secret-99", "pkce-secret-99"} {
		if strings.Contains(desc.Preview, leak) {
			t.Fatalf("approval preview leaked %q: %s", leak, desc.Preview)
		}
	}
	if !strings.Contains(desc.Preview, "visible") {
		t.Fatalf("approval preview dropped safe field: %s", desc.Preview)
	}
}
