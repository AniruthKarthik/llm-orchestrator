package main

import (
	"context"
	"encoding/json"
	"github.com/jackc/pgx/v5"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/config"
	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func TestSharedHosts(t *testing.T) {
	t.Setenv("WORKSPACES_JSON", `[
 {"id":"red","origin":"https://red.test","apiKey":"red-test-owner-key-must-have-32-bytes"},
 {"id":"blue","origin":"https://blue.test","apiKey":"blue-test-owner-key-must-have-32-bytes"}]`)
	t.Setenv("DEPLOYMENT_MODE", "development")
	t.Setenv("DATABASE_URL", "")
	t.Setenv("API_KEY", "")
	cfg := config.Load()
	service, err := openService(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := service.close(context.Background()); err != nil {
			t.Error(err)
		}
	}()
	request := func(host, key, method, body string, want int) string {
		t.Helper()
		req := httptest.NewRequest(method, "https://"+host+"/api/v1/workflows", strings.NewReader(body))
		req.Header.Set("X-API-Key", key+"-test-owner-key-must-have-32-bytes")
		res := httptest.NewRecorder()
		service.handler.ServeHTTP(res, req)
		if res.Code != want {
			t.Fatalf("%s %s: got %d want %d", host, method, res.Code, want)
		}
		return res.Body.String()
	}
	request("other.test", "red", "GET", "", 421)
	request("red.test", "blue", "GET", "", 401)
	for _, team := range []string{"red", "blue"} {
		request(team+".test", team, "POST", `{"id":"same","name":"`+team+`"}`, 201)
	}
	if got := request("red.test", "red", "GET", "", 200); !strings.Contains(got, "red") || strings.Contains(got, "blue") {
		t.Fatal(got)
	}
}

func TestFailedSharedStartupPreservesQueuedWork(t *testing.T) {
	dsn := os.Getenv("TEST_DB_URL")
	if dsn == "" {
		t.Skip("TEST_DB_URL not set")
	}
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = conn.Close(context.Background())
	}()
	schema := "startup_" + strings.ReplaceAll(core.NewID(), "-", "")
	quoted := pgx.Identifier{schema}.Sanitize()
	if _, err := conn.Exec(ctx, "CREATE SCHEMA "+quoted); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := conn.Exec(context.Background(), "DROP SCHEMA "+quoted+" CASCADE"); err != nil {
			t.Error(err)
		}
	}()
	target, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	query := target.Query()
	query.Set("search_path", schema)
	target.RawQuery = query.Encode()
	dsn = target.String()
	db, err := store.OpenWorkspace(ctx, dsn, "../../migrations", "red")
	if err != nil {
		t.Fatal(err)
	}
	wf := core.NewWorkflow("pending", "Pending", "")
	task := core.NewTask("file", "pending", "file.create", "", map[string]any{"name": "report.txt", "mediaType": "text/plain", "content": "report"}, nil)
	if err := wf.AddTask(task); err != nil {
		t.Fatal(err)
	}
	record := store.TaskToRecord(wf.ID, task)
	record.RunID = "accepted-before-boot"
	run := store.RunRecord{ID: record.RunID, WorkflowID: wf.ID, Status: store.RunQueued, CreatedAt: time.Now(), Definition: store.Definition{Workflow: store.WorkflowToRecord(wf), Tasks: []store.TaskRecord{record}}}
	if err := db.CreateRun(ctx, run, []store.TaskRecord{record}, nil); err != nil {
		t.Fatal(err)
	}
	db.Close()
	specs := []config.Workspace{
		{ID: "red", Origin: "https://red.test", APIKey: "red-owner-test-key-at-least-32-bytes", DatabaseURL: dsn},
		{ID: "blue", Origin: "https://blue.test", APIKey: "blue-owner-test-key-at-least-32-bytes", VaultKey: "invalid"},
	}
	raw, err := json.Marshal(specs)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("WORKSPACES_JSON", string(raw))
	t.Setenv("DEPLOYMENT_MODE", "development")
	t.Setenv("MIGRATIONS_PATH", "../../migrations")
	if svc, err := openService(config.Load()); err == nil {
		if err := svc.close(ctx); err != nil {
			t.Error(err)
		}
		t.Fatal("expected late workspace setup failure")
	}
	db, err = store.OpenWorkspace(ctx, dsn, "../../migrations", "red")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if got, err := db.GetRun(ctx, run.ID); err != nil || got.Status != store.RunQueued {
		t.Fatalf("failed startup changed accepted work to %s: %v", got.Status, err)
	}
}
