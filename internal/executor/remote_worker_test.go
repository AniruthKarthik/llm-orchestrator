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

	sanitized := sanitizeWorkerInput(map[string]any{
		"payload":       "hello",
		"api_key":       "sk-secret",
		"credential":    "cred-1",
		"authorization": "Bearer secret",
		"dep_outputs":   map[string]any{"secret": true},
	})
	if sanitized["payload"] != "hello" || len(sanitized) != 1 {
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
					if a.Input["mode"] == "fail" {
						_, _, _ = db.SubmitAssignmentResult(context.Background(), a.ID, "ext-1", a.LeaseEpoch, store.AssignmentFailed, nil, "worker boom")
					} else if a.Input["mode"] == "hang" {
						time.Sleep(300 * time.Millisecond)
						_, _, _ = db.SubmitAssignmentResult(context.Background(), a.ID, "ext-1", a.LeaseEpoch, store.AssignmentSucceeded, map[string]any{"late": true}, "")
					} else {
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

func TestRunIsolatedCommandSandbox(t *testing.T) {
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

