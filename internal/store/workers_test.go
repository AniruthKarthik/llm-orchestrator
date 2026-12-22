package store

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestWorkerAssignmentsLifecycle(t *testing.T) {
	for _, mode := range []string{"memory", "postgres"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			var s Store
			if mode == "memory" {
				s = NewMemoryStore()
			} else {
				pg, err := NewPostgresStore(ctx, postgresTestSchema(t), postgresTestMigrations)
				if err != nil {
					t.Fatal(err)
				}
				release, err := pg.AcquireExecutionOwner(ctx)
				if err != nil {
					pg.Close()
					t.Fatal(err)
				}
				t.Cleanup(func() { release(); pg.Close() })
				s = pg
			}

			if err := s.RegisterExternalWorker(ctx, ExternalWorker{
				ID: "w1", KeyDigest: "dig-1", ActionType: "remote.echo",
				AllowedDestinations: []string{"https://api.example.com/v1/"},
				MaxOutputBytes:      128, MaxTimeoutMs: 5000, CreatedBy: "owner",
			}); err != nil {
				t.Fatal(err)
			}
			// Listing never leaks key digest.
			list, err := s.ListExternalWorkers(ctx)
			if err != nil || len(list) != 1 || list[0].KeyDigest != "" {
				t.Fatalf("worker list leaked digest or missing: %+v (%v)", list, err)
			}

			// Enqueue + atomic claim.
			if err := s.RegisterExternalWorker(ctx, ExternalWorker{
				ID: "w2", KeyDigest: "dig-2", ActionType: "remote.echo",
				AllowedDestinations: []string{"https://other.example.com/v1"},
				MaxTimeoutMs:        5000,
			}); err != nil {
				t.Fatal(err)
			}
			a, err := s.EnqueueAssignment(ctx, WorkerAssignment{
				ID: "a1", ActionType: "remote.echo", RunID: "r1", WorkflowID: "wf", TaskID: "t1",
				Input: map[string]any{"msg": "hi"}, ScratchScope: "ws:default/assignment:a1",
				Destination: "https://api.example.com/v1/resource",
				Deadline:    time.Now().UTC().Add(5 * time.Second),
			})
			if err != nil || a.Status != AssignmentQueued {
				t.Fatalf("enqueue: %+v (%v)", a, err)
			}
			if _, ok, err := s.ClaimNextAssignment(ctx, "w2"); err != nil || ok {
				t.Fatalf("worker without the destination grant received work: claimed=%v err=%v", ok, err)
			}
			claimed, ok, err := s.ClaimNextAssignment(ctx, "w1")
			if err != nil || !ok || claimed.LeaseEpoch != 1 || claimed.WorkerID != "w1" {
				t.Fatalf("claim: %+v ok=%v err=%v", claimed, ok, err)
			}
			// Second claim returns empty.
			if _, ok, err := s.ClaimNextAssignment(ctx, "w1"); err != nil || ok {
				t.Fatalf("expected empty queue, got ok=%v err=%v", ok, err)
			}
			// Stale lease epoch rejected.
			if _, _, err := s.SubmitAssignmentResult(ctx, "a1", "w1", 0, AssignmentSucceeded, map[string]any{"ok": true}, ""); !errors.Is(err, ErrConflict) {
				t.Fatalf("stale lease accepted: %v", err)
			}
			// Oversized output rejected.
			if _, _, err := s.SubmitAssignmentResult(ctx, "a1", "w1", 1, AssignmentSucceeded, map[string]any{"blob": strings.Repeat("x", 256)}, ""); !errors.Is(err, ErrOutputTooLarge) {
				t.Fatalf("oversized output accepted: %v", err)
			}
			// Valid result succeeds; duplicate delivery is idempotent.
			res, dup, err := s.SubmitAssignmentResult(ctx, "a1", "w1", 1, AssignmentSucceeded, map[string]any{"echo": "hi"}, "")
			if err != nil || dup || res.Status != AssignmentSucceeded {
				t.Fatalf("submit: %+v dup=%v err=%v", res, dup, err)
			}
			resDup, dup, err := s.SubmitAssignmentResult(ctx, "a1", "w1", 1, AssignmentSucceeded, map[string]any{"echo": "different"}, "")
			if err != nil || !dup || resDup.Output["echo"] != "hi" {
				t.Fatalf("duplicate submit mutated output: %+v dup=%v err=%v", resDup, dup, err)
			}

			// Cancel bumps lease epoch so late submission is rejected as stale.
			if _, err := s.EnqueueAssignment(ctx, WorkerAssignment{
				ID: "a2", ActionType: "remote.echo", ScratchScope: "ws:default/assignment:a2",
				Deadline: time.Now().UTC().Add(5 * time.Second),
			}); err != nil {
				t.Fatal(err)
			}
			c2, ok, err := s.ClaimNextAssignment(ctx, "w1")
			if err != nil || !ok {
				t.Fatalf("claim a2: %v", err)
			}
			if err := s.CancelAssignment(ctx, "a2"); err != nil {
				t.Fatal(err)
			}
			if _, _, err := s.SubmitAssignmentResult(ctx, "a2", "w1", c2.LeaseEpoch, AssignmentSucceeded, map[string]any{"late": true}, ""); !errors.Is(err, ErrConflict) {
				t.Fatalf("canceled assignment accepted late result: %v", err)
			}

			if _, err := s.EnqueueAssignment(ctx, WorkerAssignment{
				ID: "expired", ActionType: "remote.echo", ScratchScope: "ws:default/assignment:expired",
				Deadline: time.Now().Add(5 * time.Second),
			}); err != nil {
				t.Fatal(err)
			}
			late, ok, err := s.ClaimNextAssignment(ctx, "w1")
			if err != nil || !ok || late.ID != "expired" {
				t.Fatalf("claim expiring assignment: %+v (%v)", late, err)
			}
			past := time.Now().Add(-time.Second)
			switch database := s.(type) {
			case *MemoryStore:
				database.mutex.Lock()
				current := database.assignments[late.ID]
				current.Deadline = past
				database.assignments[late.ID] = current
				database.mutex.Unlock()
			case *PostgresStore:
				if _, err := database.pool.Exec(ctx, "UPDATE worker_assignments SET deadline=$2 WHERE id=$1", late.ID, past); err != nil {
					t.Fatal(err)
				}
			}
			if _, _, err := s.SubmitAssignmentResult(ctx, late.ID, "w1", late.LeaseEpoch, AssignmentSucceeded, nil, ""); !errors.Is(err, ErrConflict) {
				t.Fatalf("late result was accepted: %v", err)
			}
			if final, err := s.GetAssignment(ctx, late.ID); err != nil || final.Status != AssignmentExpired {
				t.Fatalf("expiration was not committed: %+v (%v)", final, err)
			}

			// Revoke worker immediately blocks claims and results.
			if _, err := s.EnqueueAssignment(ctx, WorkerAssignment{
				ID: "a3", ActionType: "remote.echo", ScratchScope: "ws:default/assignment:a3",
				Deadline: time.Now().UTC().Add(5 * time.Second),
			}); err != nil {
				t.Fatal(err)
			}
			c3, _, _ := s.ClaimNextAssignment(ctx, "w1")
			if err := s.RevokeExternalWorker(ctx, "w1"); err != nil {
				t.Fatal(err)
			}
			if _, err := s.ExternalWorkerByDigest(ctx, "dig-1"); !errors.Is(err, ErrNotFound) {
				t.Fatalf("revoked worker still authenticated: %v", err)
			}
			if _, _, err := s.ClaimNextAssignment(ctx, "w1"); !errors.Is(err, ErrWorkerRevoked) {
				t.Fatalf("revoked worker claimed work: %v", err)
			}
			if _, _, err := s.SubmitAssignmentResult(ctx, "a3", "w1", c3.LeaseEpoch, AssignmentSucceeded, map[string]any{"ok": true}, ""); !errors.Is(err, ErrWorkerRevoked) {
				t.Fatalf("revoked worker submitted result: %v", err)
			}
		})
	}
}
