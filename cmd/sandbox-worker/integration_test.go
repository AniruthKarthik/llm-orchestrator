package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/agents"
	"github.com/AniruthKarthik/llm-orchestrator/internal/api"
	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/executor"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
	"github.com/jackc/pgx/v5"
)

func openWorkerTestWorkspace(t *testing.T, databaseURL string) *store.PostgresStore {
	t.Helper()
	dsn, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := pgx.Connect(t.Context(), databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	schema := "sandbox_worker_" + strings.ToLower(rand.Text())
	identifier := pgx.Identifier{schema}.Sanitize()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := admin.Exec(ctx, "DROP SCHEMA "+identifier+" CASCADE"); err != nil {
			t.Error(err)
		}
		if err := admin.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	if _, err := admin.Exec(t.Context(), "CREATE SCHEMA "+identifier); err != nil {
		t.Fatal(err)
	}
	query := dsn.Query()
	query.Set("search_path", schema)
	dsn.RawQuery = query.Encode()
	db, err := store.NewPostgresStore(t.Context(), dsn.String(), "../../migrations")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	release, err := db.AcquireExecutionOwner(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	return db
}

func TestDockerWorkerPostgresRoundTrip(t *testing.T) {
	databaseURL, image := os.Getenv("TEST_DB_URL"), os.Getenv("TEST_SANDBOX_IMAGE")
	if databaseURL == "" || image == "" {
		t.Skip("requires TEST_DB_URL and a locally built TEST_SANDBOX_IMAGE")
	}
	docker, err := newDockerRunner(os.Getenv("TEST_SANDBOX_DOCKER_SOCKET"), image, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	db := openWorkerTestWorkspace(t, databaseURL)
	bus := events.NewEventBus(1)
	exec := executor.NewExecutor(executor.NewWorkerRegistry(), agents.NewAgentRegistry(),
		core.NewMemoryRegistry(), core.NewToolRegistry(), core.NewToolPolicy(), bus, db)
	const owner = "sandbox-worker-fixture-owner-key"
	t.Setenv("API_KEY", owner)
	server := api.NewServer(exec, db, bus, "postgres")
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(ctx); err != nil {
			t.Error(err)
		}
		if err := bus.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	})
	var receiptRequests atomic.Int32
	var duplicateReceipt, cancelActiveLease atomic.Bool
	routes := server.Routes()
	fixture := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/result") {
			routes.ServeHTTP(w, r)
			return
		}
		if cancelActiveLease.Load() {
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/worker/assignments/"), "/result")
			if err := db.CancelAssignment(r.Context(), id); err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			routes.ServeHTTP(w, r)
			return
		}
		result := httptest.NewRecorder()
		routes.ServeHTTP(result, r)
		if result.Code == http.StatusOK && receiptRequests.Add(1) == 1 {
			// The real handler committed the receipt. Lose its first reply.
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		var body struct{ Duplicate bool }
		if err := json.Unmarshal(result.Body.Bytes(), &body); result.Code == http.StatusOK && err == nil {
			duplicateReceipt.Store(body.Duplicate)
		}
		for key, values := range result.Header() {
			w.Header()[key] = values
		}
		w.WriteHeader(result.Code)
		_, _ = w.Write(result.Body.Bytes())
	}))
	defer fixture.Close()

	register, err := http.NewRequestWithContext(t.Context(), http.MethodPost, fixture.URL+"/api/v1/workers",
		strings.NewReader(`{"id":"offline-worker","actionType":"sandbox.run","allowedDestinations":["offline.invalid"],"maxOutputBytes":256,"maxTimeoutMs":8000}`))
	if err != nil {
		t.Fatal(err)
	}
	register.Header.Set("X-API-Key", owner)
	resp, err := fixture.Client().Do(register)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var registered struct{ WorkerKey string }
	if resp.StatusCode != http.StatusCreated || json.NewDecoder(resp.Body).Decode(&registered) != nil || registered.WorkerKey == "" {
		t.Fatalf("worker enrollment failed with status %d", resp.StatusCode)
	}
	ctx, stop := context.WithTimeout(t.Context(), 22*time.Second)
	defer stop()
	startWorkflow := func(id string) (*core.Workflow, *core.Task, <-chan error) {
		t.Helper()
		wf := core.NewWorkflow(id, "Worker Docker roundtrip", "")
		task := core.NewTask("keys", id, "sandbox.run", "", map[string]any{
			"workerId": "offline-worker", "kind": "script", "operation": "json.keys", "timeoutSeconds": 8,
			"allowedHosts": []any{"offline.invalid"}, "input": map[string]any{"beta": 2, "alpha": 1, "password": "fixture-only"},
		}, nil)
		if err := wf.AddTask(task); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- exec.Execute(executor.WithActor(ctx, "owner"), wf) }()
		return wf, task, done
	}
	wf, task, done := startWorkflow("worker-docker-roundtrip")

	// Exercise the actual trusted container on a disposable development
	// daemon. The runnable command applies the additional rootless gate.
	var jobs int
	runner := func(ctx context.Context, raw json.RawMessage, cap int) ([]byte, error) {
		jobs++
		return docker.runContainer(ctx, raw, cap)
	}
	poller, err := newWorker(fixture.URL, registered.WorkerKey, fixture.Client().Transport, runner)
	if err != nil {
		t.Fatal(err)
	}
	pollAssignment := func(worker *worker) error {
		t.Helper()
		for {
			claimed, err := worker.poll(ctx)
			if err != nil || claimed {
				return err
			}
			if !waitFor(ctx, 25*time.Millisecond) {
				t.Fatal("worker could not claim the live sandbox assignment")
			}
		}
	}
	if err := pollAssignment(poller); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("workflow did not finish after the live worker receipt")
	}
	if jobs != 1 || receiptRequests.Load() != 2 || !duplicateReceipt.Load() {
		t.Fatalf("lost result reply caused unexpected retries: jobs=%d receipts=%d duplicate=%t", jobs, receiptRequests.Load(), duplicateReceipt.Load())
	}
	output := task.GetOutput()
	raw, err := json.Marshal(output["result"])
	if err != nil || string(raw) != `{"keys":["alpha","beta"]}` || output["executionMode"] != "external_worker" {
		t.Fatalf("unexpected workflow output: %s (%v)", raw, err)
	}
	effects, err := db.ListActionEffects(ctx, wf.RunID, store.EffectSucceeded, 10)
	if err != nil || len(effects) != 1 || effects[0].ExternalRef != output["externalRef"] {
		t.Fatalf("worker result lost its durable effect reference: %v (%v)", effects, err)
	}
	restarted, err := newWorker(fixture.URL, registered.WorkerKey, fixture.Client().Transport, runner)
	if err != nil {
		t.Fatal(err)
	}
	if claimed, err := restarted.poll(ctx); claimed || err != nil {
		t.Fatalf("restarted worker got a duplicate assignment: claimed=%t error=%v", claimed, err)
	}

	cancelActiveLease.Store(true)
	_, canceledTask, canceled := startWorkflow("worker-docker-canceled")
	var status workerHTTPError
	if err := pollAssignment(restarted); !errors.As(err, &status) || status != http.StatusConflict {
		t.Fatalf("canceled live lease accepted a result: %v", err)
	}
	select {
	case err := <-canceled:
		if err == nil || canceledTask.GetOutput()["result"] != nil {
			t.Fatal("canceled live lease produced a successful workflow result")
		}
	case <-ctx.Done():
		t.Fatal("workflow did not observe the canceled live lease")
	}

}
