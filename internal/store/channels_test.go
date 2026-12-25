package store

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestChannelIdentitiesAndDeliveriesStore(t *testing.T) {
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

			if _, err := s.PutChannelIdentity(ctx, ChannelIdentity{Channel: "telegram", ExternalUserID: "u1", MemberID: "m1"}); !errors.Is(err, ErrInvalid) {
				t.Fatalf("expected unsupported channel error, got %v", err)
			}

			ci, err := s.PutChannelIdentity(ctx, ChannelIdentity{
				Channel: "slack", ExternalUserID: "U123", MemberID: "ap-1",
				AllowedChannels: []string{"C-OPS"}, Enabled: true, CreatedBy: "owner",
			})
			if err != nil {
				t.Fatal(err)
			}
			if !ci.AllowsRoom("C-OPS") || ci.AllowsRoom("C-OTHER") {
				t.Fatalf("bad room allowlist: %+v", ci)
			}
			got, err := s.GetChannelIdentity(ctx, "slack", "U123")
			if err != nil || got.MemberID != "ap-1" {
				t.Fatalf("get identity mismatch: %+v (%v)", got, err)
			}
			list, err := s.ListChannelIdentities(ctx, "slack")
			if err != nil || len(list) != 1 {
				t.Fatalf("list identity mismatch: %+v (%v)", list, err)
			}

			// Atomic delivery deduplication.
			fresh1, err := s.ClaimChannelDelivery(ctx, "slack", "Ev-1", "PROCESSED")
			if err != nil || !fresh1 {
				t.Fatalf("first claim should be fresh: fresh=%v err=%v", fresh1, err)
			}
			fresh2, err := s.ClaimChannelDelivery(ctx, "slack", "Ev-1", "PROCESSED")
			if err != nil || fresh2 {
				t.Fatalf("second claim should be duplicate: fresh=%v err=%v", fresh2, err)
			}

			if err := s.DeleteChannelIdentity(ctx, "slack", "U123"); err != nil {
				t.Fatal(err)
			}
			if _, err := s.GetChannelIdentity(ctx, "slack", "U123"); !errors.Is(err, ErrNotFound) {
				t.Fatalf("expected ErrNotFound after delete, got %v", err)
			}
		})
	}
}

func TestChannelGoalAdmissionAtomicStore(t *testing.T) {
	for _, mode := range []string{"memory", "postgres"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			var s Store = NewMemoryStore()
			if mode == "postgres" {
				pg, err := NewPostgresStore(ctx, postgresTestSchema(t), postgresTestMigrations)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(pg.Close)
				s = pg
			}

			const actor = "chat-operator"
			if err := s.CreateMember(ctx, Member{ID: actor, Role: "operator", Kind: "user", KeyDigest: actor}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.PutChannelIdentity(ctx, ChannelIdentity{
				Channel: "slack", ExternalUserID: "U-OPS", MemberID: actor, AllowedChannels: []string{"ops"}, Enabled: true,
			}); err != nil {
				t.Fatal(err)
			}
			enqueue := func(event, room string) error {
				a := ChannelGoalAdmission{Channel: "slack", DeliveryID: event, ExternalUserID: "U-OPS", RoomID: room}
				id := a.RunID()
				wf := WorkflowRecord{ID: "goal-" + id}
				run := RunRecord{
					ID: id, WorkflowID: wf.ID, Status: RunQueued, CreatedAt: time.Now().UTC(),
					Definition: Definition{RequestedBy: actor, Workflow: wf, GoalPlan: &GoalPlanSnapshot{}},
					Admission:  RunAdmission{ChannelGoal: &a},
				}
				return s.CreateRun(ctx, run, nil, nil)
			}
			if _, err := s.SetBudget(ctx, BudgetPolicy{MaxConcurrentRuns: 1}); err != nil {
				t.Fatal(err)
			}
			if err := enqueue("first", "wrong"); !errors.Is(err, ErrAdmissionActor) {
				t.Fatalf("expected room rejection at commit, got %v", err)
			}
			if err := s.SetMemberRole(ctx, actor, "reader"); err != nil {
				t.Fatal(err)
			}
			if err := enqueue("first", "ops"); !errors.Is(err, ErrAdmissionActor) {
				t.Fatalf("expected role rejection at commit, got %v", err)
			}
			if err := s.SetMemberRole(ctx, actor, "operator"); err != nil {
				t.Fatal(err)
			}
			results := make(chan error, 2)
			for range 2 {
				go func() { results <- enqueue("first", "ops") }()
			}
			first, second := <-results, <-results
			if first == nil {
				first, second = second, first
			}
			if !errors.Is(first, ErrChannelGoalDuplicate) || second != nil {
				t.Fatalf("expected one admission and one duplicate, got %v and %v", first, second)
			}
			if err := enqueue("quota-retry", "ops"); !errors.Is(err, ErrBudgetExhausted) {
				t.Fatalf("expected queued admission to reserve quota, got %v", err)
			}
			runs, err := s.ListRuns(ctx, "", "", 100)
			if err != nil || len(runs) != 1 {
				t.Fatalf("expected one accepted goal, got %v (%v)", runs, err)
			}
			regular := WorkflowRecord{ID: "regular-workflow", RunID: "regular-run"}
			if err := s.CreateRun(ctx, RunRecord{
				ID: regular.RunID, WorkflowID: regular.ID, Status: RunQueued, CreatedAt: time.Now().UTC(),
				Definition: Definition{Workflow: regular},
			}, nil, nil); err != nil {
				t.Fatal(err)
			}
			if err := s.StartRun(ctx, regular, nil); !errors.Is(err, ErrBudgetExhausted) {
				t.Fatalf("normal run took the reserved chat slot: %v", err)
			}
			chatID := (ChannelGoalAdmission{Channel: "slack", DeliveryID: "first"}).RunID()
			chat := WorkflowRecord{ID: "goal-" + chatID, RunID: chatID}
			if err := s.StartRun(ctx, chat, nil); err != nil {
				t.Fatalf("chat run could not claim its own reserved slot: %v", err)
			}
			if _, err := s.SetBudget(ctx, BudgetPolicy{}); err != nil {
				t.Fatal(err)
			}
			if err := enqueue("quota-retry", "ops"); err != nil {
				t.Fatalf("quota rejection consumed the delivery: %v", err)
			}
			for i := 2; i < 30; i++ {
				if err := enqueue(fmt.Sprintf("event-%d", i), "ops"); err != nil {
					t.Fatal(err)
				}
			}
			if err := enqueue("rate-limited", "ops"); !errors.Is(err, ErrChannelGoalRateLimit) {
				t.Fatalf("expected intake rate limit, got %v", err)
			}
			runs, err = s.ListRuns(ctx, "", "", 100)
			if err != nil || len(runs) != 31 {
				t.Fatalf("expected 30 goals and one queued normal run, got %d (%v)", len(runs), err)
			}
			if fresh, err := s.ClaimChannelDelivery(ctx, "slack", "rate-limited", "TEST"); err != nil || !fresh {
				t.Fatalf("rate rejection consumed the delivery: %v (%v)", fresh, err)
			}
		})
	}
}
