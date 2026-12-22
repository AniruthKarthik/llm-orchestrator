package executor

import (
	"crypto/md5"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/agents"
	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/secrets"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
	"github.com/jackc/pgx/v5"
)

func TestGoogleConnectorsPostgresIdempotencyAndUncertainEffects(t *testing.T) {
	baseURL := os.Getenv("TEST_DB_URL")
	if baseURL == "" {
		t.Skip("TEST_DB_URL is required for PostgreSQL Google connector tests")
	}
	ctx := t.Context()
	dsn, err := url.Parse(baseURL)
	if err != nil {
		t.Fatal(err)
	}
	schema := "orch_gws_" + strings.ToLower(rand.Text())
	admin, err := pgx.Connect(ctx, baseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = admin.Close(ctx)
	}()
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+pgx.Identifier{schema}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(ctx, "DROP SCHEMA IF EXISTS "+pgx.Identifier{schema}.Sanitize()+" CASCADE")
	})
	q := dsn.Query()
	q.Set("search_path", schema)
	dsn.RawQuery = q.Encode()

	pg, err := store.NewPostgresStore(ctx, dsn.String(), "../../migrations")
	if err != nil {
		t.Fatal(err)
	}
	release, err := pg.AcquireExecutionOwner(ctx)
	if err != nil {
		pg.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { release(); pg.Close() })

	keyBytes := make([]byte, 32)
	_, _ = rand.Read(keyBytes)
	vault, err := secrets.NewVault(pg, base64.StdEncoding.EncodeToString(keyBytes))
	if err != nil {
		t.Fatal(err)
	}

	var appendCalls, uploadCalls, sendCalls, mail500 atomic.Int32
	dlBytes := []byte("postgres-persisted-drive-bytes")
	dlSum := md5.Sum(dlBytes)
	dlMD5 := hex.EncodeToString(dlSum[:])
	attBytes := []byte("postgres-gmail-attachment")
	attEnc := base64.RawURLEncoding.EncodeToString(attBytes)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && strings.Contains(r.URL.Path, ":append"):
			appendCalls.Add(1)
			_, _ = w.Write([]byte(`{"updates":{"updatedRows":1}}`))
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/upload/drive/v3/files"):
			uploadCalls.Add(1)
			_, _ = w.Write([]byte(`{"id":"drv-pg-1"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/drive/v3/files/drv-pg-dl" && r.URL.Query().Get("alt") != "media":
			_, _ = fmt.Fprintf(w, `{"id":"drv-pg-dl","name":"pg.txt","mimeType":"text/plain","size":"%d","md5Checksum":%q}`, len(dlBytes), dlMD5)
		case r.Method == http.MethodGet && r.URL.Path == "/drive/v3/files/drv-pg-dl" && r.URL.Query().Get("alt") == "media":
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write(dlBytes)
		case r.Method == http.MethodGet && r.URL.Path == "/gmail/v1/users/me/threads/th-pg":
			_, _ = fmt.Fprintf(w, `{"id":"th-pg","messages":[{"id":"m1","payload":{"headers":[{"name":"Subject","value":"PG"}],"parts":[{"filename":"../../evil.txt","mimeType":"text/plain","body":{"attachmentId":"a1"}}]}}]}`)
		case r.Method == http.MethodGet && r.URL.Path == "/gmail/v1/users/me/messages/m1/attachments/a1":
			_, _ = fmt.Fprintf(w, `{"data":%q}`, attEnc)
		case r.Method == http.MethodPost && r.URL.Path == "/gmail/v1/users/me/messages/send":
			sendCalls.Add(1)
			if mail500.Load() == 1 {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"error":"ambiguous"}`))
				return
			}
			_, _ = w.Write([]byte(`{"id":"pg-sent-1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	exp := time.Now().UTC().Add(time.Hour)
	allScopes := []string{sheetsWriteScope, driveFullScope, gmailReadScope, gmailSendScope}
	if err := vault.PutConnectorGrant(ctx, "conn-gws-pg", "", "google_workspace", secrets.OAuthTokenBundle{
		AccessToken: "pg-tok", ExpiresAt: exp, Scopes: allScopes,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.PutConnectorGrant(ctx, store.ConnectorGrant{
		ID: "gws-pg", Provider: "google_workspace", GrantType: store.GrantTeam,
		AuthURL: "https://accounts.google.com/o/oauth2/v2/auth", TokenURL: "https://oauth2.googleapis.com/token",
		ClientID: "cid", CredentialID: "conn-gws-pg", RequestedScopes: allScopes, GrantedScopes: allScopes,
		Status: store.ConnectorConnected, ExpiresAt: &exp,
	}); err != nil {
		t.Fatal(err)
	}

	exec := NewExecutor(NewWorkerRegistry(), agents.NewAgentRegistry(), core.NewMemoryRegistry(), core.NewToolRegistry(), core.NewToolPolicy(), events.NewEventBus(32), pg)
	exec.SetConnectorTokenResolver(vault)

	runDurable := func(wfID, runID string, tasks ...*core.Task) error {
		wf := testWorkflow(t, wfID, tasks...)
		res, err := exec.Reserve(ctx, wf.ID)
		if err != nil {
			return err
		}
		if _, err := res.PrepareRun(ctx, runID, wf); err != nil {
			res.Release()
			return err
		}
		err = res.Execute(wf)
		res.Release()
		return err
	}

	// 1. Sheets append idempotency across two durable Postgres runs.
	for _, rid := range []string{"pg-sh-1", "pg-sh-2"} {
		tk := core.NewTask("ap", "wf-pg-sh", "sheets.append", "", map[string]any{
			"connectorId": "gws-pg", "spreadsheetId": "sh-1", "range": "Sheet1!A1:B1",
			"values": []any{[]any{"k", 1}}, "baseUrl": srv.URL,
		}, nil)
		tk.Options = &core.ExecutionOptions{Action: &core.ActionPolicy{Category: "record", IdempotencyKey: "pg-sh-key"}}
		if err := runDurable("wf-pg-sh", rid, tk); err != nil {
			t.Fatalf("%s failed: %v", rid, err)
		}
	}
	if appendCalls.Load() != 1 {
		t.Fatalf("expected 1 sheets append on Postgres, got %d", appendCalls.Load())
	}

	// 2. Drive download persists in Postgres files/file_versions; Drive upload deduplicates.
	dlTask := core.NewTask("dl", "wf-pg-drv", "drive.download", "", map[string]any{
		"connectorId": "gws-pg", "driveFileId": "drv-pg-dl", "targetFileId": "f-pg-dl", "baseUrl": srv.URL,
	}, nil)
	if err := runDurable("wf-pg-drv", "pg-drv-dl", dlTask); err != nil {
		t.Fatalf("drive.download on Postgres failed: %v", err)
	}
	gotDL, err := pg.ReadFile(ctx, core.FileHandle{WorkspaceID: pg.WorkspaceID(), ID: "f-pg-dl", Version: 1})
	if err != nil || string(gotDL.Data) != string(dlBytes) {
		t.Fatalf("postgres downloaded file mismatch: err=%v", err)
	}
	for _, rid := range []string{"pg-up-1", "pg-up-2"} {
		tk := core.NewTask("up", "wf-pg-up", "drive.upload", "", map[string]any{
			"connectorId": "gws-pg", "file": gotDL.Handle, "baseUrl": srv.URL,
		}, nil)
		tk.Options = &core.ExecutionOptions{Action: &core.ActionPolicy{Category: "file", IdempotencyKey: "pg-up-key"}}
		if err := runDurable("wf-pg-up", rid, tk); err != nil {
			t.Fatalf("%s failed: %v", rid, err)
		}
	}
	if uploadCalls.Load() != 1 {
		t.Fatalf("expected 1 drive upload on Postgres, got %d", uploadCalls.Load())
	}

	// 3. Gmail fetch sanitizes path traversal filename ("../../evil.txt" -> "evil.txt") and persists attachment on Postgres.
	ft := core.NewTask("ft", "wf-pg-gm", "gmail.fetch", "", map[string]any{
		"connectorId": "gws-pg", "threadId": "th-pg", "saveAttachments": true, "baseUrl": srv.URL,
	}, nil)
	if err := runDurable("wf-pg-gm", "pg-gm-ft", ft); err != nil {
		t.Fatalf("gmail.fetch on Postgres failed: %v", err)
	}
	rawAtts, _ := json.Marshal(ft.GetOutput()["attachments"])
	var atts []struct {
		Name   string          `json:"name"`
		Handle core.FileHandle `json:"handle"`
	}
	_ = json.Unmarshal(rawAtts, &atts)
	if len(atts) != 1 || atts[0].Name != "evil.txt" {
		t.Fatalf("expected sanitized attachment filename evil.txt, got %+v", atts)
	}
	if f, err := pg.ReadFile(ctx, atts[0].Handle); err != nil || string(f.Data) != string(attBytes) {
		t.Fatalf("gmail attachment bytes mismatch on Postgres: err=%v", err)
	}

	// 4. Gmail ambiguous HTTP 500 persists UNCERTAIN effect in Postgres; retry blocks resend.
	mail500.Store(1)
	sendTask := func() *core.Task {
		tk := core.NewTask("sn", "wf-pg-mail", "gmail.send", "", map[string]any{
			"connectorId": "gws-pg", "to": []any{"ops@company.test"}, "subject": "Alert", "body": "Hi", "baseUrl": srv.URL,
		}, nil)
		tk.Options = &core.ExecutionOptions{Action: &core.ActionPolicy{Category: "message", IdempotencyKey: "pg-mail-unc"}}
		return tk
	}
	if err := runDurable("wf-pg-mail", "pg-mail-1", sendTask()); !errors.Is(err, store.ErrEffectUncertain) && !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatalf("expected UNCERTAIN on Postgres HTTP 500 gmail.send, got %v", err)
	}
	effects, err := pg.ListActionEffects(ctx, "", store.EffectUncertain, 10)
	if err != nil || len(effects) != 1 {
		t.Fatalf("expected 1 UNCERTAIN effect in Postgres, got %+v (%v)", effects, err)
	}
	// Retry without resolving MUST stay blocked with ZERO extra HTTP send calls!
	if err := runDurable("wf-pg-mail", "pg-mail-2", sendTask()); !errors.Is(err, store.ErrEffectUncertain) {
		t.Fatalf("expected retry of UNCERTAIN send to fail closed, got %v", err)
	}
	if sendCalls.Load() != 1 {
		t.Fatalf("expected ZERO extra send attempts while UNCERTAIN, got %d", sendCalls.Load())
	}
}
