package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
)

func TestActionPolicyValidation(t *testing.T) {
	for _, category := range []string{"message", "file", "record", "publish", "spend"} {
		opts := &core.ExecutionOptions{Action: &core.ActionPolicy{
			Category: category, Operation: "op", Destination: "dest", Scope: "scope", IdempotencyKey: "k1", ApprovalTTLMs: 60_000,
		}}
		if err := opts.Validate(nil); err != nil {
			t.Fatalf("category %s rejected: %v", category, err)
		}
		cloned := opts.Clone()
		cloned.Action.Destination = "changed"
		if opts.Action.Destination != "dest" {
			t.Fatal("ActionPolicy clone mutated original")
		}
	}
	for _, bad := range []core.ActionPolicy{
		{Category: "unknown"},
		{Category: "message", Destination: "bad\ndest"},
		{Category: "spend", ApprovalTTLMs: -1},
		{Category: "publish", ApprovalTTLMs: core.MaxApprovalTTL + 1},
	} {
		if err := (&core.ExecutionOptions{Action: &bad}).Validate(nil); err == nil {
			t.Fatalf("expected invalid policy error for %+v", bad)
		}
	}
}

func TestStoreApprovalsAndEffectsLifecycle(t *testing.T) {
	for _, mode := range []string{"memory", "postgres"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			var s Store
			var dsn string
			if mode == "memory" {
				s = NewMemoryStore()
			} else {
				dsn = postgresTestSchema(t)
				pg, err := NewPostgresStore(ctx, dsn, postgresTestMigrations)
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

			now := time.Now().UTC().Truncate(time.Microsecond)
			wf := WorkflowRecord{ID: "wf", Name: "WF", Status: "RUNNING", RunID: "r1", CreatedAt: now, StartedAt: &now}
			task := TaskRecord{ID: "t1", WorkflowID: wf.ID, Name: "Send", Status: "PENDING", RunID: wf.RunID, CreatedAt: now}
			run := RunRecord{ID: wf.RunID, WorkflowID: wf.ID, Status: RunQueued, CreatedAt: now,
				Definition: Definition{Workflow: wf, Tasks: []TaskRecord{task}}, Projected: true}
			if err := s.CreateRun(ctx, run, []TaskRecord{task}, nil); err != nil {
				t.Fatal(err)
			}
			if err := s.StartRun(ctx, wf, []TaskRecord{task}); err != nil {
				t.Fatal(err)
			}

			// Expired approval cannot be approved.
			past := now.Add(-time.Minute)
			task.Status, task.Attempt, task.StartedAt = "WAITING_FOR_APPROVAL", 1, &now
			expiredApp := ApprovalRecord{
				ID: "app-exp", RunID: run.ID, WorkflowID: wf.ID, TaskID: task.ID, TaskName: task.Name,
				Status: ApprovalPending, Category: "message", Operation: "message.send",
				Destination: "slack:#ops", Scope: "workspace:default", Preview: `{"text":"hi"}`,
				ParamDigest: "dig1", RequestedBy: "alice", CreatedAt: now, ExpiresAt: &past,
			}
			if err := s.SaveApproval(ctx, expiredApp, task); err != nil {
				t.Fatal(err)
			}
			expiredApp.Status, expiredApp.DecidedBy, expiredApp.DecidedAt = ApprovalApproved, "approver-1", &now
			if err := s.DecideRunApproval(ctx, expiredApp); !errors.Is(err, ErrApprovalExpired) {
				t.Fatalf("expected ErrApprovalExpired, got %v", err)
			}

			// Valid approval records actor/reason/time and can transition APPROVED -> INVALIDATED.
			future := now.Add(time.Hour)
			app := expiredApp
			app.ID, app.Status, app.ExpiresAt, app.DecidedAt, app.DecidedBy = "app-ok", ApprovalPending, &future, nil, ""
			if err := s.SaveApproval(ctx, app, task); err != nil {
				t.Fatal(err)
			}
			app.Status, app.DecidedBy, app.Reason, app.DecidedAt = ApprovalApproved, "approver-1", "looks good", &now
			if err := s.DecideRunApproval(ctx, app); err != nil {
				t.Fatal(err)
			}
			// Cannot re-decide as rejected after approved.
			dup := app
			dup.Status = ApprovalRejected
			if err := s.DecideRunApproval(ctx, dup); !errors.Is(err, ErrConflict) {
				t.Fatalf("expected ErrConflict overwriting approved, got %v", err)
			}
			// Changed parameters invalidate even an approved record.
			inv := app
			inv.Status, inv.DecidedBy, inv.Reason = ApprovalInvalidated, "system", "parameters changed"
			if err := s.DecideRunApproval(ctx, inv); err != nil {
				t.Fatal(err)
			}
			all, err := s.ListApprovals(ctx, "INVALIDATED", 10)
			if err != nil || len(all) != 1 || all[0].ID != "app-ok" || all[0].Reason != "parameters changed" || all[0].Destination != "slack:#ops" {
				t.Fatalf("invalidated approvals: %+v (%v)", all, err)
			}

			// ActionEffect lifecycle: fresh -> succeeded -> duplicate returns cached result -> digest mismatch rejected.
			eff := ActionEffect{
				IdempotencyKey: "k-msg-1", RunID: run.ID, WorkflowID: wf.ID, TaskID: task.ID,
				ApprovalID: app.ID, Category: "message", Operation: "message.send",
				Destination: "slack:#ops", Scope: "workspace:default", ParamDigest: "d1", RequestedBy: "alice",
			}
			got, proceed, err := s.BeginActionEffect(ctx, eff)
			if err != nil || !proceed || got.Status != EffectPending || got.Attempts != 1 {
				t.Fatalf("begin fresh: %+v proceed=%v err=%v", got, proceed, err)
			}
			if _, _, err := s.BeginActionEffect(ctx, eff); !errors.Is(err, ErrEffectUncertain) {
				t.Fatalf("expected ErrEffectUncertain while pending, got %v", err)
			}
			if _, err := s.FinishActionEffect(ctx, eff.IdempotencyKey, EffectSucceeded, "ext-123", map[string]any{"sent": true}, ""); err != nil {
				t.Fatal(err)
			}
			dupEff, proceed, err := s.BeginActionEffect(ctx, eff)
			if err != nil || proceed || dupEff.ExternalRef != "ext-123" || dupEff.Result["sent"] != true {
				t.Fatalf("duplicate succeeded effect: %+v proceed=%v err=%v", dupEff, proceed, err)
			}
			badDigest := eff
			badDigest.ParamDigest = "d2"
			if _, _, err := s.BeginActionEffect(ctx, badDigest); !errors.Is(err, ErrConflict) {
				t.Fatalf("expected digest conflict, got %v", err)
			}

			// Pending effect becomes UNCERTAIN on InterruptRuns; human resolves not_applied -> retry allowed.
			pendingEff := eff
			pendingEff.IdempotencyKey, pendingEff.ParamDigest = "k-crash-1", "d-crash"
			if _, proceed, err := s.BeginActionEffect(ctx, pendingEff); err != nil || !proceed {
				t.Fatalf("begin crash effect: %v", err)
			}
			if count, err := s.InterruptRuns(ctx); err != nil || count != 1 {
				t.Fatalf("interrupt: %d %v", count, err)
			}
			uncertain, err := s.GetActionEffect(ctx, "k-crash-1")
			if err != nil || uncertain.Status != EffectUncertain {
				t.Fatalf("expected UNCERTAIN after crash, got %+v (%v)", uncertain, err)
			}
			if _, err := s.ResolveActionEffect(ctx, "k-crash-1", ResolutionNotApplied, "owner", "", "verified absent"); err != nil {
				t.Fatal(err)
			}
			// Reopen postgres store to verify durability across restart.
			if mode == "postgres" {
				reopened, err := NewPostgresStore(ctx, dsn, postgresTestMigrations)
				if err != nil {
					t.Fatal(err)
				}
				defer reopened.Close()
				s = reopened
			}
			persistedApps, err := s.ListApprovals(ctx, "ALL", 10)
			if err != nil || len(persistedApps) != 2 {
				t.Fatalf("approvals after restart: %+v (%v)", persistedApps, err)
			}
			reloaded, proceed, err := s.BeginActionEffect(ctx, pendingEff)
			if err != nil || !proceed || reloaded.Attempts != 2 {
				t.Fatalf("retry after not_applied resolution: %+v proceed=%v err=%v", reloaded, proceed, err)
			}
			// Already-succeeded effect survived restart and still deduplicates.
			reloadedOK, proceed, err := s.BeginActionEffect(ctx, eff)
			if err != nil || proceed || reloadedOK.ExternalRef != "ext-123" {
				t.Fatalf("succeeded effect lost across restart: %+v proceed=%v err=%v", reloadedOK, proceed, err)
			}
			// Check owner_epoch fencing rejects stale writer on action_effects.
			if mode == "postgres" {
				stale := s.(*PostgresStore)
				stale.ownerEpoch.Store(0)
				ownerB, err := NewPostgresStore(ctx, dsn, postgresTestMigrations)
				if err != nil {
					t.Fatal(err)
				}
				defer ownerB.Close()
				// Bump epoch via write without lock conflict by testing explicit stale epoch.
				stale.ownerEpoch.Store(9999)
				if _, err := stale.FinishActionEffect(context.Background(), "k-crash-1", EffectFailed, "", nil, "stale"); !errors.Is(err, ErrConflict) {
					t.Fatalf("stale owner finished effect: %v", err)
				}
			}
		})
	}
}

