package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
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

func TestEnterpriseLoadDrill(t *testing.T) {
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
}

func TestDeploymentDrillServer(t *testing.T) {
	ready := os.Getenv("DRILL_READY_FILE")
	if ready == "" {
		t.Skip("deployment drill subprocess")
	}
	svc, err := openService(config.Load())
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = listener.Close()
	}()
	if err := svc.activate(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ready, []byte(listener.Addr().String()), 0600); err != nil {
		t.Fatal(err)
	}
	t.Fatal((&http.Server{Handler: svc.handler, ReadHeaderTimeout: 5 * time.Second}).Serve(listener))
}

func TestDeploymentCrashAndRestore(t *testing.T) {
	if os.Getenv("TEST_DEPLOYMENT_DRILL") != "1" {
		t.Skip("set TEST_DEPLOYMENT_DRILL=1 with a disposable PostgreSQL fixture")
	}
	baseURL := os.Getenv("TEST_DB_URL")
	if baseURL == "" {
		t.Fatal("TEST_DB_URL is required")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	source := createDrillDatabase(t, ctx, baseURL)
	target := createDrillDatabase(t, ctx, baseURL)
	admin, err := pgx.Connect(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	_, schemaErr := admin.Exec(ctx, "CREATE SCHEMA alpha; CREATE SCHEMA beta")
	if err := errors.Join(schemaErr, admin.Close(ctx)); err != nil {
		t.Fatal(err)
	}
	specs := func(base string) []config.Workspace {
		var out []config.Workspace
		for _, id := range []string{"alpha", "beta"} {
			u, err := url.Parse(base)
			if err != nil {
				t.Fatal(err)
			}
			q := u.Query()
			q.Set("search_path", id)
			u.RawQuery = q.Encode()
			out = append(out, config.Workspace{
				ID: id, Origin: "https://" + id + ".example.test", APIKey: strings.Repeat(id, 8),
				DatabaseURL: u.String(), OverlapPolicies: map[string]string{"shared-wf": "queue"},
			})
		}
		return out
	}
	src := specs(source)
	address, kill := startDrillServer(t, ctx, src)
	client := &http.Client{Timeout: 3 * time.Second}
	defer client.CloseIdleConnections()
	request := func(ws config.Workspace, method, path, key, body string, status int) []byte {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, "http://"+address+"/api/v1"+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Host = ws.ID + ".example.test"
		req.Header.Set("Authorization", "Bearer "+ws.APIKey)
		req.Header.Set("Idempotency-Key", key)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			_ = resp.Body.Close()
		}()
		data, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != status {
			t.Fatalf("%s %s %s: got %d %s, want %d (%v)", ws.ID, method, path, resp.StatusCode, data, status, err)
		}
		return data
	}
	const wf = "/workflows/shared-wf"
	for _, ws := range src {
		def := fmt.Sprintf(`{"id":"shared-wf","name":%q,"tasks":[{"id":"step","name":"file.create","requiresApproval":true,"input":{"name":%q,"mediaType":"text/plain","content":%q}}]}`, ws.ID, ws.ID+".txt", ws.ID)
		request(ws, "POST", "/workflows", "", def, http.StatusCreated)
	}
	submit := func(ws config.Workspace, key string) string {
		t.Helper()
		var accepted struct{ RunID string }
		data := request(ws, "POST", wf+"/execute", key, "", http.StatusAccepted)
		if err := json.Unmarshal(data, &accepted); err != nil || accepted.RunID == "" {
			t.Fatalf("missing admitted run ID: %s (%v)", data, err)
		}
		return accepted.RunID
	}

	open := func(ws config.Workspace) *store.PostgresStore {
		t.Helper()
		s, err := store.OpenWorkspace(ctx, ws.DatabaseURL, "../../migrations", ws.ID)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(s.Close)
		return s
	}
	read := func(s *store.PostgresStore, id string) store.RunDetail {
		t.Helper()
		run, err := s.GetRun(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return run
	}
	isApproval := func(run store.RunDetail, status string) bool {
		return len(run.Approvals) == 1 && run.Approvals[0].Status == status
	}
	alpha := open(src[0])
	active := submit(src[0], "active")
	waitForDrill(t, 10*time.Second, "active run with a durable pending approval", func() bool {
		run := read(alpha, active)
		return run.Status == store.RunRunning && isApproval(run, store.ApprovalPending)
	})
	queued := submit(src[0], "queued")
	if queued == active || read(alpha, queued).Status != store.RunQueued {
		t.Fatal("second run was not durably queued behind the approval")
	}
	kill()
	if run := read(alpha, active); run.Status != store.RunRunning || !isApproval(run, store.ApprovalPending) {
		t.Fatalf("forced stop did not preserve the pre-recovery checkpoint: %+v", run)
	}

	backup := exec.CommandContext(ctx, "bash", "../../scripts/backup-restore-drill.sh")
	backup.Env = append(os.Environ(), "SOURCE_DB_URL="+source, "TARGET_DB_URL="+target)
	if log, err := backup.CombinedOutput(); err != nil {
		t.Fatalf("backup/restore failed: %v\n%s", err, log)
	}
	dst := specs(target)
	address, _ = startDrillServer(t, ctx, dst)
	restored := open(dst[0])
	run := read(restored, active)
	if run.Status != store.RunInterrupted || !isApproval(run, store.ApprovalExpired) {
		t.Fatalf("restored active run or approval was not interrupted: %+v", run)
	}
	waitForDrill(t, 10*time.Second, "restored queued run awaiting its own approval", func() bool {
		run = read(restored, queued)
		return run.Status == store.RunRunning && isApproval(run, store.ApprovalPending)
	})
	decision, err := json.Marshal(map[string]string{"approvalId": run.Approvals[0].ID})
	if err != nil {
		t.Fatal(err)
	}
	request(dst[0], "POST", wf+"/tasks/step/approve", "", string(decision), http.StatusOK)
	waitForDrill(t, 10*time.Second, "restored queued run completion", func() bool {
		return read(restored, queued).Status == store.RunCompleted
	})
	if got := submit(dst[0], "queued"); got != queued {
		t.Fatalf("replayed admission returned %s, want %s", got, queued)
	}
	request(dst[1], "GET", "/executions/"+queued+"/status", "", "", http.StatusNotFound)
	for _, ws := range dst {
		var workflow store.WorkflowRecord
		if err := json.Unmarshal(request(ws, "GET", wf, "", "", http.StatusOK), &workflow); err != nil || workflow.Name != ws.ID {
			t.Fatalf("restored workflow is not isolated to %s: %+v (%v)", ws.ID, workflow, err)
		}
	}
	if read(alpha, queued).Status != store.RunQueued {
		t.Fatal("restored runtime modified the source database")
	}
}

func createDrillDatabase(t *testing.T, ctx context.Context, baseURL string) string {
	t.Helper()
	admin, err := pgx.Connect(ctx, baseURL)
	if err != nil {
		t.Fatal(err)
	}
	name := "orch_drill_" + strings.ToLower(rand.Text())
	ident := pgx.Identifier{name}.Sanitize()
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+ident+" TEMPLATE template0"); err != nil {
		t.Fatal(errors.Join(err, admin.Close(ctx)))
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := admin.Exec(ctx, "DROP DATABASE IF EXISTS "+ident+" WITH (FORCE)"); err != nil {
			t.Error(err)
		}
		if err := admin.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	u, err := url.Parse(baseURL)
	if err != nil {
		t.Fatal(err)
	}
	u.Path, u.RawPath = "/"+name, ""
	query := u.Query()
	query.Del("database")
	query.Del("dbname")
	u.RawQuery = query.Encode()
	dsn := u.String()
	fixture, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	var database string
	checkErr := fixture.QueryRow(ctx, "SELECT current_database()").Scan(&database)
	if err := errors.Join(checkErr, fixture.Close(ctx)); err != nil {
		t.Fatal(err)
	}
	if database != name {
		t.Fatalf("connected to database %q, want disposable fixture %q", database, name)
	}
	return dsn
}

func startDrillServer(t *testing.T, ctx context.Context, specs []config.Workspace) (string, func()) {
	t.Helper()
	manifest, err := json.Marshal(specs)
	if err != nil {
		t.Fatal(err)
	}
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	migrations, err := filepath.Abs("../../migrations")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	ready := filepath.Join(dir, "ready")
	log, err := os.Create(filepath.Join(dir, "server.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = log.Close()
	}()
	cmd := exec.CommandContext(ctx, program, "-test.run=^TestDeploymentDrillServer$")
	cmd.Dir = dir
	cmd.Env = []string{"WORKSPACES_JSON=" + string(manifest), "MIGRATIONS_PATH=" + migrations, "DRILL_READY_FILE=" + ready}
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	kill := sync.OnceFunc(func() {
		if err := cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
			t.Error(err)
		}
		err := <-done
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != -1 {
			t.Errorf("expected forced server termination: %v", err)
		}
	})
	t.Cleanup(kill)
	var addr string
	waitForDrill(t, 15*time.Second, "server startup", func() bool {
		data, err := os.ReadFile(ready)
		if err == nil {
			addr = string(data)
			return addr != ""
		}
		select {
		case err := <-done:
			done <- err
			log, _ := os.ReadFile(log.Name())
			t.Fatalf("drill server exited: %v\n%s", err, log)
			return false
		default:
			return false
		}
	})
	return addr, kill
}

func waitForDrill(t *testing.T, timeout time.Duration, checkpoint string, ready func() bool) {
	t.Helper()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for !ready() {
		select {
		case <-timer.C:
			t.Fatalf("timed out waiting for %s", checkpoint)
		case <-ticker.C:
		}
	}
}
