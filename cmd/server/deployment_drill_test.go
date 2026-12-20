package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/config"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
	"github.com/jackc/pgx/v5"
)

func createIsolatedSchemaURL(t *testing.T, baseURL string) (string, func()) {
	t.Helper()
	dsn, err := url.Parse(baseURL)
	if err != nil {
		t.Fatal(err)
	}
	schema := "orch_drill_" + strings.ToLower(rand.Text())
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	admin, err := pgx.Connect(ctx, baseURL)
	if err != nil {
		t.Fatal(err)
	}
	ident := pgx.Identifier{schema}.Sanitize()
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+ident); err != nil {
		_ = admin.Close(ctx)
		t.Fatal(err)
	}
	cleanup := func() {
		c, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		_, _ = admin.Exec(c, "DROP SCHEMA "+ident+" CASCADE")
		_ = admin.Close(c)
	}
	q := dsn.Query()
	q.Set("search_path", schema)
	dsn.RawQuery = q.Encode()
	return dsn.String(), cleanup
}

func TestEnterpriseLoadAndRestartDrill(t *testing.T) {
	baseURL := os.Getenv("TEST_DB_URL")
	if baseURL == "" {
		t.Skip("TEST_DB_URL is required for the enterprise deployment drill")
	}
	alphaURL, cleanAlpha := createIsolatedSchemaURL(t, baseURL)
	defer cleanAlpha()
	betaURL, cleanBeta := createIsolatedSchemaURL(t, baseURL)
	defer cleanBeta()

	keyA := strings.Repeat("a", 32)
	keyB := strings.Repeat("b", 32)
	cfg := &config.Config{
		WorkspaceID: "alpha",
		Database:    config.DatabaseConfig{MigrationsPath: "../../migrations"},
	}
	specA := config.Workspace{
		ID: "alpha", Origin: "https://alpha.example.test", APIKey: keyA, DatabaseURL: alphaURL,
		OverlapPolicies: map[string]string{"shared-wf": "queue"},
	}
	specB := config.Workspace{
		ID: "beta", Origin: "https://beta.example.test", APIKey: keyB, DatabaseURL: betaURL,
		OverlapPolicies: map[string]string{"shared-wf": "queue"},
	}
	rtA, err := openRuntime(cfg, specA, true)
	if err != nil {
		t.Fatal(err)
	}
	rtB, err := openRuntime(cfg, specB, true)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if rtA != nil {
			_ = rtA.close(context.Background())
		}
		if rtB != nil {
			_ = rtB.close(context.Background())
		}
	}()

	req := func(h http.Handler, host, key, method, path, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "https://"+host+"/api/v1"+path, strings.NewReader(body))
		r.Host = host
		if key != "" {
			r.Header.Set("Authorization", "Bearer "+key)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s %s got %d want %d: %s", host, method, path, w.Code, want, w.Body)
		}
		return w
	}

	// Verify readiness probes on both workspaces.
	req(rtA.handler, "alpha.example.test", "", "GET", "/ready", "", 200)
	req(rtB.handler, "beta.example.test", "", "GET", "/ready", "", 200)

	// Author identical workflow/task IDs and upload distinct files in both workspaces.
	req(rtA.handler, "alpha.example.test", keyA, "POST", "/workflows", `{"id":"shared-wf","name":"Alpha","tasks":[{"id":"step","name":"file.create","input":{"name":"alpha.txt","mediaType":"text/plain","content":"alpha-data"}}]}`, 201)
	req(rtB.handler, "beta.example.test", keyB, "POST", "/workflows", `{"id":"shared-wf","name":"Beta","tasks":[{"id":"step","name":"file.create","input":{"name":"beta.txt","mediaType":"text/plain","content":"beta-data"}}]}`, 201)

	// Representative concurrent load: 6 runs per workspace (queued FIFO per workspace).
	const runsPerWS = 6
	var wg sync.WaitGroup
	latencies := make(chan time.Duration, runsPerWS*2)
	submit := func(rt *workspaceRuntime, host, key string, i int) {
		defer wg.Done()
		start := time.Now()
		res := req(rt.handler, host, key, "POST", "/workflows/shared-wf/execute", "", 202)
		var accepted struct{ RunID string }
		_ = json.Unmarshal(res.Body.Bytes(), &accepted)
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			st := req(rt.handler, host, key, "GET", "/executions/"+accepted.RunID+"/status", "", 200)
			if strings.Contains(st.Body.String(), `"COMPLETED"`) {
				latencies <- time.Since(start)
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Errorf("%s run %d (%s) did not complete within 10s", host, i, accepted.RunID)
	}
	for i := range runsPerWS {
		wg.Add(2)
		go submit(rtA, "alpha.example.test", keyA, i)
		go submit(rtB, "beta.example.test", keyB, i)
	}
	wg.Wait()
	close(latencies)
	var durs []time.Duration
	for d := range latencies {
		durs = append(durs, d)
	}
	if len(durs) != runsPerWS*2 {
		t.Fatalf("expected %d completed runs, got %d", runsPerWS*2, len(durs))
	}
	sort.Slice(durs, func(i, j int) bool { return durs[i] < durs[j] })
	p95 := durs[(len(durs)*95+99)/100-1]
	if p95 > 5*time.Second {
		t.Fatalf("p95 latency exceeded SLO (5s): %s", p95)
	}
	t.Logf("load drill: %d runs completed, p95=%s", len(durs), p95)

	// Verify strict cross-workspace isolation (files, auth, workflows).
	req(rtA.handler, "alpha.example.test", keyB, "GET", "/workflows", "", 401)
	req(rtB.handler, "beta.example.test", keyA, "GET", "/files", "", 401)
	filesA := req(rtA.handler, "alpha.example.test", keyA, "GET", "/files", "", 200).Body.String()
	filesB := req(rtB.handler, "beta.example.test", keyB, "GET", "/files", "", 200).Body.String()
	if strings.Contains(filesA, "beta.txt") || strings.Contains(filesB, "alpha.txt") {
		t.Fatalf("cross-workspace file exposure detected: alpha=%s beta=%s", filesA, filesB)
	}

	// Simulate forced restart recovery on alpha: seed a QUEUED run and a RUNNING run directly in DB, then reopen runtime.
	_ = rtA.close(context.Background())
	rtA = nil
	pg, err := store.OpenWorkspace(t.Context(), alphaURL, "../../migrations", "alpha")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	wfRec := store.WorkflowRecord{ID: "shared-wf", Name: "Alpha", Status: "PENDING", CreatedAt: now}
	taskRec := store.TaskRecord{ID: "step", WorkflowID: "shared-wf", Name: "file.create", Status: "PENDING", Input: map[string]any{"name": "queued.txt", "mediaType": "text/plain", "content": "survived"}, CreatedAt: now}
	qTask := taskRec
	qTask.RunID = "drill-queued"
	if err := pg.CreateRun(t.Context(), store.RunRecord{
		ID: "drill-queued", WorkflowID: "shared-wf", Status: store.RunQueued, CreatedAt: now,
		Definition: store.Definition{Workflow: wfRec, Tasks: []store.TaskRecord{taskRec}},
	}, []store.TaskRecord{qTask}, nil); err != nil {
		pg.Close()
		t.Fatal(err)
	}
	rTask := taskRec
	rTask.RunID = "drill-running"
	rWf := wfRec
	rWf.RunID, rWf.Status, rWf.StartedAt = "drill-running", "RUNNING", &now
	if err := pg.CreateRun(t.Context(), store.RunRecord{
		ID: "drill-running", WorkflowID: "shared-wf", Status: store.RunQueued, CreatedAt: now,
		Definition: store.Definition{Workflow: wfRec, Tasks: []store.TaskRecord{taskRec}},
	}, []store.TaskRecord{rTask}, nil); err != nil {
		pg.Close()
		t.Fatal(err)
	}
	if err := pg.StartRun(t.Context(), rWf, []store.TaskRecord{rTask}); err != nil {
		pg.Close()
		t.Fatal(err)
	}
	pg.Close()

	// Reopen runtime alpha — RUNNING becomes INTERRUPTED, QUEUED recovers and completes.
	rtA, err = openRuntime(cfg, specA, true)
	if err != nil {
		t.Fatal(err)
	}
	launch, _, err := rtA.prepareRecovery()
	if err != nil {
		t.Fatal(err)
	}
	launch()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		st := req(rtA.handler, "alpha.example.test", keyA, "GET", "/executions/drill-queued/status", "", 200).Body.String()
		if strings.Contains(st, `"COMPLETED"`) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	qStatus := req(rtA.handler, "alpha.example.test", keyA, "GET", "/executions/drill-queued/status", "", 200).Body.String()
	rStatus := req(rtA.handler, "alpha.example.test", keyA, "GET", "/executions/drill-running/status", "", 200).Body.String()
	if !strings.Contains(qStatus, `"COMPLETED"`) || !strings.Contains(rStatus, `"INTERRUPTED"`) {
		t.Fatalf("unexpected restart recovery states: queued=%s running=%s", qStatus, rStatus)
	}
}
