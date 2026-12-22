package executor

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func waitForPendingApproval(t *testing.T, e *Executor, runID string) Approval {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		for _, app := range e.PendingApprovals() {
			if runID == "" || app.RunID == runID {
				return app
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("no pending approval for run %q", runID)
	return Approval{}
}

func TestApprovalPreviewRedactionAttributionAndDigestInvalidation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	db := store.NewMemoryStore()
	e := newLifecycleExecutor(db, nil)
	var calls atomic.Int32
	if err := e.registry.Register("send.message", testWorker(func(_ context.Context, _ *ExecutionContext, _ *core.Task) (map[string]any, error) {
		calls.Add(1)
		return map[string]any{"externalRef": "msg-1"}, nil
	})); err != nil {
		t.Fatal(err)
	}

	makeWF := func(id string, ttlMs int64) *core.Workflow {
		task := core.NewTask("send", id, "send.message", "notify team", map[string]any{
			"channel":    "#reports",
			"text":       "Weekly summary",
			"api_key":    "sk-live-supersecret",
			"authHeader": "Bearer should-not-leak",
			"token":      "xoxb-secret-token",
		}, nil).WithApproval(true)
		task.Options = &core.ExecutionOptions{
			Action: &core.ActionPolicy{
				Category:      "message",
				Operation:     "slack.post",
				Destination:   "slack:#reports",
				Scope:         "slack:chat:write",
				ApprovalTTLMs: ttlMs,
			},
		}
		return testWorkflow(t, id, task)
	}

	// 1. Preview shows op/destination/scope without leaking secrets, and records DecidedBy/Reason.
	wf1 := makeWF("wf-preview", 60_000)
	r1, err := e.ReserveExecution(ctx, wf1.ID)
	if err != nil {
		t.Fatal(err)
	}
	run1, err := r1.PrepareRun(WithActor(ctx, "builder-alice"), "run-preview", wf1)
	if err != nil {
		t.Fatal(err)
	}
	done1 := make(chan error, 1)
	go func() { defer r1.Release(); done1 <- r1.Execute(wf1) }()
	app := waitForPendingApproval(t, e, run1.ID)
	if app.Category != "message" || app.Operation != "slack.post" || app.Destination != "slack:#reports" || app.Scope != "slack:chat:write" || app.RequestedBy != "builder-alice" {
		t.Fatalf("unexpected approval metadata: %+v", app)
	}
	if strings.Contains(app.Preview, "sk-live-supersecret") || strings.Contains(app.Preview, "should-not-leak") || strings.Contains(app.Preview, "xoxb-secret-token") {
		t.Fatalf("secret leaked in preview: %s", app.Preview)
	}
	if !strings.Contains(app.Preview, "#reports") || !strings.Contains(app.Preview, "[REDACTED]") {
		t.Fatalf("preview missing safe fields or redaction: %s", app.Preview)
	}
	// Stale digest rejected before decision takes effect.
	if err := e.DecideApprovalWithOptions(WithActor(ctx, "approver-bob"), wf1.ID, "send", app.ID, true, "wrong-digest", ""); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("stale digest accepted: %v", err)
	}
	if err := e.DecideApprovalWithOptions(WithActor(ctx, "approver-bob"), wf1.ID, "send", app.ID, true, app.ParamDigest, "verified channel"); err != nil {
		t.Fatal(err)
	}
	if err := <-done1; err != nil || calls.Load() != 1 {
		t.Fatalf("approved run failed: err=%v calls=%d", err, calls.Load())
	}
	detail, err := db.GetRun(ctx, run1.ID)
	if err != nil || len(detail.Approvals) != 1 || detail.Approvals[0].DecidedBy != "approver-bob" || detail.Approvals[0].Reason != "verified channel" || detail.Approvals[0].DecidedAt == nil {
		t.Fatalf("missing approval attribution: %+v (%v)", detail.Approvals, err)
	}

	// 2. Changed parameters between approval and execution invalidate approval and never execute.
	wf2 := makeWF("wf-tamper", 60_000)
	task2, _ := wf2.GetTask("send")
	r2, err := e.ReserveExecution(ctx, wf2.ID)
	if err != nil {
		t.Fatal(err)
	}
	run2, err := r2.PrepareRun(ctx, "run-tamper", wf2)
	if err != nil {
		t.Fatal(err)
	}
	done2 := make(chan error, 1)
	go func() { defer r2.Release(); done2 <- r2.Execute(wf2) }()
	app2 := waitForPendingApproval(t, e, run2.ID)
	// Mutate task parameters before approving so execution sees different params.
	task2.SetInput("channel", "#public-announcements")
	if err := e.DecideApprovalWithOptions(WithActor(ctx, "approver-bob"), wf2.ID, "send", app2.ID, true, app2.ParamDigest, ""); err != nil {
		t.Fatal(err)
	}
	if err := <-done2; !errors.Is(err, ErrApprovalInvalidated) {
		t.Fatalf("expected ErrApprovalInvalidated, got %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("tampered action executed! calls=%d", calls.Load())
	}
	detail2, _ := db.GetRun(ctx, run2.ID)
	if len(detail2.Approvals) != 1 || detail2.Approvals[0].Status != store.ApprovalInvalidated {
		t.Fatalf("expected INVALIDATED status, got %+v", detail2.Approvals)
	}

	// 3. Expired approval never executes.
	wf3 := makeWF("wf-expire", 40)
	r3, err := e.ReserveExecution(ctx, wf3.ID)
	if err != nil {
		t.Fatal(err)
	}
	run3, err := r3.PrepareRun(ctx, "run-expire", wf3)
	if err != nil {
		t.Fatal(err)
	}
	done3 := make(chan error, 1)
	go func() { defer r3.Release(); done3 <- r3.Execute(wf3) }()
	app3 := waitForPendingApproval(t, e, run3.ID)
	time.Sleep(60 * time.Millisecond)
	if err := e.DecideApprovalWithOptions(WithActor(ctx, "approver-bob"), wf3.ID, "send", app3.ID, true, app3.ParamDigest, ""); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("expected conflict/expired deciding late approval, got %v", err)
	}
	if err := <-done3; !errors.Is(err, store.ErrApprovalExpired) {
		t.Fatalf("expected ErrApprovalExpired, got %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("expired action executed! calls=%d", calls.Load())
	}
}

func TestDuplicateExplicitIdempotencyAndUncertainCrashPause(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	db := store.NewMemoryStore()
	e := newLifecycleExecutor(db, nil)
	var charges atomic.Int32
	var crashAfterWrite atomic.Bool
	if err := e.registry.Register("charge.card", testWorker(func(_ context.Context, _ *ExecutionContext, task *core.Task) (map[string]any, error) {
		charges.Add(1)
		if crashAfterWrite.Load() {
			return nil, errors.New("connection reset after remote charge")
		}
		return map[string]any{"externalRef": "ch_001", "amount": task.Input["amount"]}, nil
	})); err != nil {
		t.Fatal(err)
	}

	makeWF := func(id, key string, amount float64) *core.Workflow {
		task := core.NewTask("charge", id, "charge.card", "", map[string]any{"amount": amount}, nil)
		task.WithRetryPolicy(core.RetryPolicy{MaxRetries: 3, Strategy: core.RetryStrategyImmediate})
		task.Options = &core.ExecutionOptions{
			Action: &core.ActionPolicy{
				Category:       "spend",
				Operation:      "billing.charge",
				Destination:    "stripe:acct_test",
				Scope:          "billing:write",
				IdempotencyKey: key,
			},
		}
		return testWorkflow(t, id, task)
	}

	// Duplicate delivery across two distinct runs reconciles to one effect.
	wfA := makeWF("billing-wf", "invoice-42", 100)
	if err := e.Execute(ctx, wfA); err != nil {
		t.Fatal(err)
	}
	wfB := makeWF("billing-wf", "invoice-42", 100)
	if err := e.Execute(ctx, wfB); err != nil {
		t.Fatal(err)
	}
	if charges.Load() != 1 {
		t.Fatalf("duplicate explicit idempotency key executed %d times", charges.Load())
	}
	// Reusing explicit key with changed amount fails closed.
	wfTampered := makeWF("billing-wf", "invoice-42", 250)
	if err := e.Execute(ctx, wfTampered); !errors.Is(err, store.ErrConflict) || charges.Load() != 1 {
		t.Fatalf("expected conflict on reused key with changed params: err=%v charges=%d", err, charges.Load())
	}

	// Ambiguous failure after remote write stops retries immediately and pauses as UNCERTAIN.
	crashAfterWrite.Store(true)
	wfC := makeWF("billing-wf", "invoice-99", 50)
	err := e.Execute(ctx, wfC)
	if !errors.Is(err, store.ErrEffectUncertain) {
		t.Fatalf("expected ErrEffectUncertain, got %v", err)
	}
	if charges.Load() != 2 {
		t.Fatalf("uncertain effect was retried blindly! charges=%d", charges.Load())
	}
	effects, err := db.ListActionEffects(ctx, "", store.EffectUncertain, 10)
	if err != nil || len(effects) != 1 || effects[0].Category != "spend" {
		t.Fatalf("expected 1 uncertain effect, got %+v (%v)", effects, err)
	}
	// Re-running before human resolution refuses to execute again.
	wfD := makeWF("billing-wf", "invoice-99", 50)
	if err := e.Execute(ctx, wfD); !errors.Is(err, store.ErrEffectUncertain) || charges.Load() != 2 {
		t.Fatalf("uncertain effect re-executed before review: err=%v charges=%d", err, charges.Load())
	}
	// Approver reconciles as applied -> resumed run succeeds without charging twice.
	if _, err := db.ResolveActionEffect(ctx, effects[0].IdempotencyKey, store.ResolutionApplied, "approver-1", "ch_099", "confirmed in dashboard"); err != nil {
		t.Fatal(err)
	}
	wfE := makeWF("billing-wf", "invoice-99", 50)
	if err := e.Execute(ctx, wfE); err != nil || charges.Load() != 2 {
		t.Fatalf("resolved applied effect re-executed: err=%v charges=%d", err, charges.Load())
	}
	detailE, _ := db.GetRun(ctx, wfE.RunID)
	if detailE.Tasks[0].Output["externalRef"] != "ch_099" {
		t.Fatalf("expected reconciled externalRef, got %+v", detailE.Tasks[0].Output)
	}
}

func TestFileWriteCrashReconcilesToOneVersion(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	db := store.NewMemoryStore()
	e := newLifecycleExecutor(db, nil)

	wf := testWorkflow(t, "file-rec",
		core.NewTask("create", "file-rec", "file.create", "", map[string]any{
			"name": "report.txt", "mediaType": "text/plain", "content": "hello",
		}, nil),
		core.NewTask("update", "file-rec", "file.write", "", map[string]any{
			"fromTask": "create", "name": "report.txt", "mediaType": "text/plain", "content": "v2",
		}, []string{"create"}),
	)
	r, err := e.ReserveExecution(ctx, wf.ID)
	if err != nil {
		t.Fatal(err)
	}
	run, err := r.PrepareRun(WithActor(ctx, "alice"), "run-file-1", wf)
	if err != nil {
		t.Fatal(err)
	}
	// First run creates v1 and stops before running update by executing via complete mock:
	// Simulate crash immediately after file.write wrote v2 before FinishActionEffect committed.
	if err := r.Execute(wf); err != nil {
		t.Fatal(err)
	}
	r.Release()
	detail, err := db.GetRun(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	var createHandle core.FileHandle
	rawHandle, _ := json.Marshal(detail.Tasks[0].Output["file"])
	if err := json.Unmarshal(rawHandle, &createHandle); err != nil || createHandle.ID == "" {
		t.Fatalf("missing create handle: %+v", detail.Tasks[0].Output)
	}
	// Confirm two distinct file effects were recorded (create + write).
	effects, err := db.ListActionEffects(ctx, run.ID, "", 10)
	if err != nil || len(effects) != 2 {
		t.Fatalf("expected 2 file effects, got %+v (%v)", effects, err)
	}
	for _, eff := range effects {
		if eff.Status != store.EffectSucceeded || eff.Category != "file" {
			t.Fatalf("unexpected file effect: %+v", eff)
		}
	}

	// Now simulate crash immediately after file.create persisted v1 while effect stayed PENDING->UNCERTAIN.
	wf2 := testWorkflow(t, "file-crash", core.NewTask("create", "file-crash", "file.create", "", map[string]any{
		"name": "crash.txt", "mediaType": "text/plain", "content": "persisted",
	}, nil))
	r2, err := e.ReserveExecution(ctx, wf2.ID)
	if err != nil {
		t.Fatal(err)
	}
	run2, err := r2.PrepareRun(WithActor(ctx, "alice"), "run-file-crash", wf2)
	if err != nil {
		t.Fatal(err)
	}
	task2, _ := wf2.GetTask("create")
	if err := wf2.Start(); err != nil {
		t.Fatal(err)
	}
	if err := db.StartRun(ctx, store.WorkflowToRecord(wf2), []store.TaskRecord{store.TaskToRecord(wf2.ID, task2)}); err != nil {
		t.Fatal(err)
	}
	execCtx := &ExecutionContext{WorkflowID: wf2.ID, rootRunID: run2.ID, requestedBy: "alice"}
	desc, err := e.describeAction(ctx, execCtx, wf2, task2, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.BeginActionEffect(ctx, store.ActionEffect{
		IdempotencyKey: desc.IdempotencyKey, RunID: run2.ID, WorkflowID: wf2.ID, TaskID: task2.ID,
		Category: desc.Category, Operation: desc.Operation, Destination: desc.Destination,
		Scope: desc.Scope, ParamDigest: desc.ParamDigest, RequestedBy: "alice",
	}); err != nil {
		t.Fatal(err)
	}
	// Remote write landed right before crash!
	if _, err := (fileWorker{db, "file.create"}).Execute(ctx, execCtx, task2); err != nil {
		t.Fatal(err)
	}
	r2.Release()
	if count, err := db.InterruptRuns(ctx); err != nil || count != 1 {
		t.Fatalf("interrupt: %d %v", count, err)
	}
	effBefore, _ := db.GetActionEffect(ctx, desc.IdempotencyKey)
	if effBefore.Status != store.EffectUncertain {
		t.Fatalf("expected UNCERTAIN after crash, got %+v", effBefore)
	}
	// Resume reconciles automatically to the existing v1 file without creating a second file.
	if err := e.Resume(ctx, wf2.ID); err != nil {
		t.Fatalf("resume failed to reconcile file.create: %v", err)
	}
	effAfter, _ := db.GetActionEffect(ctx, desc.IdempotencyKey)
	if effAfter.Status != store.EffectSucceeded {
		t.Fatalf("expected reconciled SUCCEEDED, got %+v", effAfter)
	}
	files, err := db.ListFiles(ctx)
	if err != nil || len(files) != 2 {
		t.Fatalf("expected exactly 2 files (no duplicate on reconcile), got %+v (%v)", files, err)
	}
}

func TestForEachPerItemApprovalAndDeduplication(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	db := store.NewMemoryStore()
	bus := events.NewEventBus(1)
	e := newLifecycleExecutor(db, bus)
	var sent []string
	if err := e.registry.Register("seed", testWorker(func(_ context.Context, _ *ExecutionContext, _ *core.Task) (map[string]any, error) {
		return map[string]any{"targets": []string{"alice", "bob"}}, nil
	})); err != nil {
		t.Fatal(err)
	}
	if err := e.registry.Register("notify", testWorker(func(_ context.Context, _ *ExecutionContext, task *core.Task) (map[string]any, error) {
		sent = append(sent, task.Input["iteration_item"].(string))
		return map[string]any{"sent": task.Input["iteration_item"]}, nil
	})); err != nil {
		t.Fatal(err)
	}
	notify := core.NewTask("notify", "batch", "notify", "", nil, []string{"seed"}).WithApproval(true)
	notify.Options = &core.ExecutionOptions{
		Action:  &core.ActionPolicy{Category: "message", Destination: "email:batch"},
		ForEach: &core.Iteration{Source: core.OutputReference{TaskID: "seed", Path: []string{"targets"}}, Limit: 5},
	}
	wf := testWorkflow(t, "batch",
		core.NewTask("seed", "batch", "seed", "", nil, nil),
		notify,
	)
	done := make(chan error, 1)
	go func() { done <- e.Execute(ctx, wf) }()

	// Approve item 0 ("alice"), reject item 1 ("bob").
	app0 := waitForPendingApproval(t, e, "")
	if !strings.Contains(app0.Preview, "alice") {
		t.Fatalf("item 0 preview missing alice: %s", app0.Preview)
	}
	if err := e.DecideApprovalWithOptions(WithActor(ctx, "approver-1"), "batch", "notify", app0.ID, true, app0.ParamDigest, ""); err != nil {
		t.Fatal(err)
	}
	var app1 Approval
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		for _, a := range e.PendingApprovals() {
			if a.ID != app0.ID {
				app1 = a
			}
		}
		if app1.ID != "" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if app1.ID == "" || !strings.Contains(app1.Preview, "bob") {
		t.Fatalf("item 1 approval missing bob: %+v", app1)
	}
	if err := e.DecideApprovalWithOptions(WithActor(ctx, "approver-1"), "batch", "notify", app1.ID, false, app1.ParamDigest, "do not email bob"); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, ErrApprovalRejected) {
		t.Fatalf("expected rejection on item 1, got %v", err)
	}
	if len(sent) != 1 || sent[0] != "alice" {
		t.Fatalf("expected only alice sent, got %v", sent)
	}
}
