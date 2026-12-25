package executor

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func TestWorkerDestinationAllowlistAndInputSanitization(t *testing.T) {
	allowed := []string{"https://api.example.com/v1"}
	for _, okDest := range []string{"", "https://api.example.com/v1", "https://api.example.com/v1/items"} {
		if err := validateWorkerDestination(okDest, allowed); err != nil {
			t.Fatalf("expected allowed destination %q, got %v", okDest, err)
		}
	}
	for _, badDest := range []string{
		"https://api.example.com.evil.com/v1/items",
		"https://api.example.com/v1evil",
		"http://api.example.com/v1/items",
		"https://user:pass@api.example.com/v1/items",
		"https://other.example.com/v1",
	} {
		if err := validateWorkerDestination(badDest, allowed); err == nil {
			t.Fatalf("expected denied destination %q", badDest)
		}
	}
	if err := validateWorkerDestination("https://api.example.com/v1", nil); err == nil {
		t.Fatal("empty allowlist must deny explicit destination")
	}

	sanitized, err := sanitizeWorkerInput(map[string]any{
		"payload":       "hello",
		"api_key":       "sk-secret",
		"credential":    "cred-1",
		"authorization": "Bearer secret",
		"dep_outputs":   map[string]any{"secret": true},
	})
	if err != nil || sanitized["payload"] != "hello" || len(sanitized) != 1 {
		t.Fatalf("worker input leaked sensitive fields: %+v", sanitized)
	}
}

func TestRemoteWorkerExecutionFailureCancelAndLocalPrecedence(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	db := store.NewMemoryStore()
	e := newLifecycleExecutor(db, nil)

	if err := db.RegisterExternalWorker(ctx, store.ExternalWorker{
		ID: "ext-1", KeyDigest: "k1", ActionType: "remote.job",
		AllowedDestinations: []string{"https://hooks.example.com/ingest"},
		MaxOutputBytes:      4096, MaxTimeoutMs: 2000,
	}); err != nil {
		t.Fatal(err)
	}

	// Simulate an external worker polling and completing one job.
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for {
			select {
			case <-stop:
				return
			default:
				a, ok, err := db.ClaimNextAssignment(context.Background(), "ext-1")
				if err == nil && ok {
					switch a.Input["mode"] {
					case "fail":
						_, _, _ = db.SubmitAssignmentResult(context.Background(), a.ID, "ext-1", a.LeaseEpoch, store.AssignmentFailed, nil, "worker boom")
					case "hang":
						time.Sleep(300 * time.Millisecond)
						_, _, _ = db.SubmitAssignmentResult(context.Background(), a.ID, "ext-1", a.LeaseEpoch, store.AssignmentSucceeded, map[string]any{"late": true}, "")
					default:
						_, _, _ = db.SubmitAssignmentResult(context.Background(), a.ID, "ext-1", a.LeaseEpoch, store.AssignmentSucceeded, map[string]any{"echo": a.Input["text"], "scratch": a.ScratchScope}, "")
					}
				}
				time.Sleep(10 * time.Millisecond)
			}
		}
	}()

	// 1. Success path.
	wf := testWorkflow(t, "remote-ok", core.NewTask("t1", "remote-ok", "remote.job", "", map[string]any{
		"text": "hello", "destination": "https://hooks.example.com/ingest", "api_key": "must-strip",
	}, nil))
	if err := e.Execute(ctx, wf); err != nil {
		t.Fatalf("remote execute failed: %v", err)
	}
	taskRec, _ := db.GetTask(ctx, "remote-ok", "t1")
	if taskRec.Output["echo"] != "hello" || !strings.HasPrefix(taskRec.Output["scratch"].(string), "ws:default/assignment:") {
		t.Fatalf("unexpected remote output: %+v", taskRec.Output)
	}

	// 2. Denied destination fails before enqueueing.
	wfBadDest := testWorkflow(t, "remote-bad-dest", core.NewTask("t1", "remote-bad-dest", "remote.job", "", map[string]any{
		"destination": "https://evil.example.com/steal",
	}, nil))
	if err := e.Execute(ctx, wfBadDest); err == nil {
		t.Fatal("expected unapproved destination to fail")
	}

	// 3. Failure propagates cleanly.
	wfFail := testWorkflow(t, "remote-fail", core.NewTask("t1", "remote-fail", "remote.job", "", map[string]any{"mode": "fail"}, nil))
	if err := e.Execute(ctx, wfFail); err == nil || !strings.Contains(err.Error(), "worker boom") {
		t.Fatalf("expected worker boom error, got %v", err)
	}

	// 4. Local compiled worker keeps precedence over external worker with same name.
	if err := e.registry.Register("remote.job", testWorker(func(context.Context, *ExecutionContext, *core.Task) (map[string]any, error) {
		return map[string]any{"source": "local"}, nil
	})); err != nil {
		t.Fatal(err)
	}
	wfLocal := testWorkflow(t, "local-wins", core.NewTask("t1", "local-wins", "remote.job", "", nil, nil))
	if err := e.Execute(ctx, wfLocal); err != nil {
		t.Fatal(err)
	}
	localRec, _ := db.GetTask(ctx, "local-wins", "t1")
	if localRec.Output["source"] != "local" {
		t.Fatalf("expected local compiled worker precedence, got %+v", localRec.Output)
	}
}

func TestRunIsolatedCommandProcessBounds(t *testing.T) {
	t.Setenv("CONTROL_PLANE_SECRET", "top-secret-never-visible")

	// Clean environment + isolated scratch dir.
	out, err := RunIsolatedCommand(t.Context(), 2*time.Second, 4096, nil, "/bin/sh", "-c", `printf "secret=%s;pwd=%s;scratch=%s" "$CONTROL_PLANE_SECRET" "$PWD" "$SCRATCH_DIR"`)
	if err != nil {
		t.Fatalf("isolated command failed: %v", err)
	}
	if strings.Contains(string(out), "top-secret-never-visible") {
		t.Fatalf("control-plane env leaked into worker: %s", out)
	}
	if !strings.Contains(string(out), "orch-worker-") {
		t.Fatalf("expected isolated scratch directory, got %s", out)
	}

	// Bounded stdout.
	if _, err := RunIsolatedCommand(t.Context(), 2*time.Second, 16, nil, "/bin/sh", "-c", "printf '0123456789abcdefOVERFLOW'"); !errors.Is(err, store.ErrOutputTooLarge) {
		t.Fatalf("expected ErrOutputTooLarge, got %v", err)
	}

	// Deadline kills hung subprocess.
	if _, err := RunIsolatedCommand(t.Context(), 100*time.Millisecond, 1024, nil, "/bin/sh", "-c", "sleep 10"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded, got %v", err)
	}
}

func TestSandboxWorkerAssignmentLifecycle(t *testing.T) {
	for _, mode := range []string{"memory", "postgres"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			var db store.Store = store.NewMemoryStore()
			if mode == "postgres" {
				db = newExecutorPostgresTestStore(t)
			}
			for _, id := range []string{"named", "other"} {
				if err := db.RegisterExternalWorker(ctx, store.ExternalWorker{
					ID: id, KeyDigest: "fixture-" + id, ActionType: "sandbox.run",
					AllowedDestinations: []string{"sandbox.example"}, MaxTimeoutMs: 3000,
				}); err != nil {
					t.Fatal(err)
				}
			}
			e := newLifecycleExecutor(db, nil)
			task := core.NewTask("delegate", "sandbox-fixture", "sandbox.run", "", map[string]any{
				"kind": "script", "workerId": "named", "allowedHosts": []any{"sandbox.example"},
				"timeoutSeconds": 2, "maxOutputBytes": 128, "input": map[string]string{"message": "sample", "password": "test-only"},
			}, nil)
			wf := testWorkflow(t, task.WorkflowID, task)
			done := make(chan error, 1)
			go func() { done <- e.Execute(ctx, wf) }()
			ticker := time.NewTicker(10 * time.Millisecond)
			defer ticker.Stop()
			var assignment store.WorkerAssignment
		claim:
			for {
				select {
				case err := <-done:
					t.Fatalf("sandbox returned before its worker completed: %v", err)
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				case <-ticker.C:
					if _, claimed, err := db.ClaimNextAssignment(ctx, "other"); err != nil || claimed {
						t.Fatalf("unselected worker claimed assignment: %v (%v)", claimed, err)
					}
					a, claimed, err := db.ClaimNextAssignment(ctx, "named")
					if err != nil {
						t.Fatal(err)
					}
					if claimed {
						assignment = a
						break claim
					}
				}
			}
			if nested, _ := assignment.Input["input"].(map[string]any); nested["password"] == "test-only" {
				t.Fatalf("assignment contains a nested sensitive input: %+v", assignment.Input)
			}
			if _, _, err := db.SubmitAssignmentResult(ctx, assignment.ID, "named", assignment.LeaseEpoch,
				store.AssignmentSucceeded, map[string]any{"result": strings.Repeat("x", 128)}, ""); !errors.Is(err, store.ErrOutputTooLarge) {
				t.Fatalf("assignment limit was ignored: %v", err)
			}
			if _, _, err := db.SubmitAssignmentResult(ctx, assignment.ID, "named", assignment.LeaseEpoch,
				store.AssignmentSucceeded, map[string]any{"result": "sample processed"}, ""); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if result, _ := task.GetOutput()["result"].(map[string]any); result["result"] != "sample processed" {
				t.Fatalf("sandbox lost the actual worker result: %+v", task.GetOutput())
			}
			if out := task.GetOutput(); out["executionMode"] != "external_worker" || out["isolated"] != false {
				t.Fatalf("unexpected delegated execution boundary: %+v", out)
			}
			effects, err := db.ListActionEffects(ctx, wf.RunID, store.EffectSucceeded, 1)
			if err != nil || len(effects) != 1 || effects[0].ExternalRef != assignment.ID {
				t.Fatalf("assignment was not recorded on the action effect: %+v (%v)", effects, err)
			}
			timedOut, cancelWait := context.WithCancel(ctx)
			cancelWait()
			awaiter := remoteWorker{store: db}
			if receipt, err := awaiter.waitForAssignment(timedOut, assignment.ID); err != nil || receipt["result"] != "sample processed" {
				t.Fatalf("deadline discarded admitted receipt: %+v (%v)", receipt, err)
			}

			worker := sandboxWorker{executor: e}
			applied, ref, value, err := worker.Reconcile(ctx, task, nil, nil, effects[0])
			if err != nil || !applied || ref != assignment.ID || value["status"] != "completed" {
				t.Fatalf("could not recover worker result from durable assignment: %v %q %+v (%v)", applied, ref, value, err)
			}
		})
	}
}
