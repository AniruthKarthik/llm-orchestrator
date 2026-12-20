package executor

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

type deniedEventStore struct{ store.Store }

func (deniedEventStore) SaveEvent(context.Context, store.EventRecord) error { return store.ErrConflict }

func TestRejectedDurableEventIsNotBroadcast(t *testing.T) {
	bus := events.NewEventBus(1)
	delivered := make(chan events.Event, 1)
	bus.Subscribe(events.StageStarted, func(event events.Event) { delivered <- event })
	e := newLifecycleExecutor(deniedEventStore{store.NewMemoryStore()}, bus)
	e.publishEvent(t.Context(), events.Event{Type: events.StageStarted, RunID: "stale-run"})
	if err := bus.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-delivered:
		t.Fatal("rejected event reached live clients")
	default:
	}
}

func TestRecoverAcceptedQueue(t *testing.T) {
	db := store.NewMemoryStore()
	before := newLifecycleExecutor(db, nil)
	wf := testWorkflow(t, "restart", core.NewTask("step", "restart", "work", "", nil, nil))
	r, err := before.Reserve(t.Context(), wf.ID)
	if err != nil {
		t.Fatal(err)
	}
	run, err := r.PrepareRun(t.Context(), "accepted", wf)
	if err != nil {
		t.Fatal(err)
	}
	r.Release()
	if count, err := db.InterruptRuns(t.Context()); err != nil || count != 0 {
		t.Fatalf("interrupted unclaimed work: %d %v", count, err)
	}
	after := newLifecycleExecutor(db, nil)
	var calls atomic.Int32
	after.registry.Register("work", testWorker(func(context.Context, *ExecutionContext, *core.Task) (map[string]any, error) {
		calls.Add(1)
		return map[string]any{"ok": true}, nil
	}))
	if err := after.RecoverQueued(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := after.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, err := db.GetRun(t.Context(), run.ID)
	if err != nil || got.Status != store.RunCompleted || calls.Load() != 1 {
		t.Fatal(got.Status, calls.Load(), err)
	}
	if err := after.RecoverQueued(t.Context()); err != nil || calls.Load() != 1 {
		t.Fatal("duplicate recovery", err)
	}
}

func TestQueuedOverlapAndCancellation(t *testing.T) {
	db := store.NewMemoryStore()
	e := newLifecycleExecutor(db, nil)
	if err := e.SetOverlapPolicies(map[string]string{"serial": "queue"}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	started := make(chan string, 3)
	release := make(chan struct{})
	e.registry.Register("work", testWorker(func(ctx context.Context, _ *ExecutionContext, task *core.Task) (map[string]any, error) {
		started <- task.RunID
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return map[string]any{"ok": true}, nil
	}))
	submit := func(id string) *Reservation {
		t.Helper()
		wf := testWorkflow(t, "serial", core.NewTask("step", "serial", "work", "", nil, nil))
		r, err := e.ReserveExecution(ctx, wf.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.PrepareRun(ctx, id, wf); err != nil {
			t.Fatal(err)
		}
		go func() { defer r.Release(); _ = r.Execute(wf) }()
		return r
	}
	submit("first")
	select {
	case id := <-started:
		if id != "first" {
			t.Fatal(id)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	submit("second")
	if err := e.CancelRun("serial", "second"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Reserve(ctx, "serial"); err == nil {
		t.Fatal("definition mutation was allowed while queued")
	}
	submit("third")
	select {
	case id := <-started:
		t.Fatal("overlapping execution", id)
	default:
	}
	close(release)
	if err := e.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	second, err := db.GetRun(ctx, "second")
	if err != nil || second.Status != store.RunCanceled {
		t.Fatal(second.Status, err)
	}
	third, err := db.GetRun(ctx, "third")
	if err != nil || third.Status != store.RunCompleted {
		t.Fatal(third.Status, err)
	}
}
