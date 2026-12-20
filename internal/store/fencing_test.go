package store

import (
	"errors"
	"testing"
	"time"
)

func TestPostgresExecutionOwnerFencing(t *testing.T) {
	dsn := postgresTestSchema(t)
	old, err := NewPostgresStore(t.Context(), dsn, postgresTestMigrations)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	release, err := old.AcquireExecutionOwner(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	wf := WorkflowRecord{ID: "workflow", Name: "work", RunID: "run", Status: "RUNNING", CreatedAt: time.Now()}
	task := TaskRecord{ID: "step", WorkflowID: wf.ID, RunID: wf.RunID, Name: "work", Status: "PENDING"}
	if err := old.CreateRun(t.Context(), RunRecord{ID: wf.RunID, WorkflowID: wf.ID, Status: RunQueued, CreatedAt: time.Now(), Definition: Definition{Workflow: wf, Tasks: []TaskRecord{task}}}, []TaskRecord{task}, nil); err != nil {
		t.Fatal(err)
	}
	if err := old.StartRun(t.Context(), wf, []TaskRecord{task}); err != nil {
		t.Fatal(err)
	}
	release()
	current, err := NewPostgresStore(t.Context(), dsn, postgresTestMigrations)
	if err != nil {
		t.Fatal(err)
	}
	defer current.Close()
	releaseNew, err := current.AcquireExecutionOwner(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer releaseNew()
	if err := old.FinishRun(t.Context(), wf, RunCompleted, ""); !errors.Is(err, ErrConflict) {
		t.Fatal("stale completion accepted", err)
	}
	if err := old.SaveEvent(t.Context(), EventRecord{ID: "stale", RunID: wf.RunID, WorkflowID: wf.ID, Type: "TASK_TOKEN_USAGE", Timestamp: time.Now()}); !errors.Is(err, ErrConflict) {
		t.Fatal("stale event accepted", err)
	}
	if n, err := current.InterruptRuns(t.Context()); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	got, err := current.GetRun(t.Context(), wf.RunID)
	if err != nil || got.Status != RunInterrupted {
		t.Fatal(got.Status, err)
	}
}
