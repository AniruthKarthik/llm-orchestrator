package store

import (
	"errors"
	"testing"
	"time"
)

func TestHandoffsStoreLifecycle(t *testing.T) {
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

			if err := s.RecordHandoff(ctx, HandoffRecord{ID: "bad"}); !errors.Is(err, ErrInvalid) {
				t.Fatalf("expected invalid error, got %v", err)
			}

			t0 := time.Now().UTC().Truncate(time.Microsecond)
			h1 := HandoffRecord{
				ID:                   "h-1",
				ParentRunID:          "parent-1",
				ChildRunID:           "child-1",
				Depth:                1,
				Capability:           "research",
				SelectedAgentID:      "agent-a",
				SelectedAgentVersion: 2,
				Goal:                 "Analyze report",
				Reason:               "matched published capability",
				CreatedAt:            t0,
			}
			h2 := HandoffRecord{
				ID:                   "h-2",
				ParentRunID:          "parent-1",
				ChildRunID:           "child-2",
				Depth:                1,
				Capability:           "summary",
				SelectedAgentID:      "agent-b",
				SelectedAgentVersion: 1,
				Goal:                 "Analyze report",
				Reason:               "matched published capability",
				CreatedAt:            t0.Add(time.Millisecond),
			}
			hOther := HandoffRecord{
				ID:                   "h-other",
				ParentRunID:          "parent-2",
				ChildRunID:           "child-3",
				Depth:                1,
				Capability:           "audit",
				SelectedAgentID:      "agent-c",
				SelectedAgentVersion: 1,
				Goal:                 "Other goal",
				CreatedAt:            t0.Add(2 * time.Millisecond),
			}

			if err := s.RecordHandoff(ctx, h1); err != nil {
				t.Fatal(err)
			}
			if err := s.RecordHandoff(ctx, h1); !errors.Is(err, ErrConflict) {
				t.Fatalf("expected conflict on duplicate handoff, got %v", err)
			}
			if err := s.RecordHandoff(ctx, h2); err != nil {
				t.Fatal(err)
			}
			if err := s.RecordHandoff(ctx, hOther); err != nil {
				t.Fatal(err)
			}

			if err := s.UpdateHandoff(ctx, "missing", HandoffCompleted, nil, ""); !errors.Is(err, ErrNotFound) {
				t.Fatalf("expected not found on missing handoff, got %v", err)
			}
			if err := s.UpdateHandoff(ctx, "h-1", HandoffCompleted, map[string]any{"findings": []any{"ok"}}, ""); err != nil {
				t.Fatal(err)
			}
			if err := s.UpdateHandoff(ctx, "h-2", HandoffFailed, nil, "provider error"); err != nil {
				t.Fatal(err)
			}

			list, err := s.ListHandoffs(ctx, "parent-1")
			if err != nil {
				t.Fatal(err)
			}
			if len(list) != 2 {
				t.Fatalf("got %d handoffs for parent-1, want 2", len(list))
			}
			if list[0].ID != "h-1" || list[0].Status != HandoffCompleted || list[0].FinishedAt == nil || list[0].SelectedAgentVersion != 2 {
				t.Fatalf("unexpected h-1: %+v", list[0])
			}
			if list[0].Output == nil || list[0].Output["findings"] == nil {
				t.Fatalf("expected persisted output map on h-1: %+v", list[0])
			}
			if list[1].ID != "h-2" || list[1].Status != HandoffFailed || list[1].Error != "provider error" {
				t.Fatalf("unexpected h-2: %+v", list[1])
			}

			all, err := s.ListHandoffs(ctx, "")
			if err != nil {
				t.Fatal(err)
			}
			if len(all) != 3 {
				t.Fatalf("got %d total handoffs, want 3", len(all))
			}
		})
	}
}

