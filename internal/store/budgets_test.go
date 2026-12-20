package store

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestBudgetConcurrentEnforcement(t *testing.T) {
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

			if _, err := s.SetBudget(ctx, BudgetPolicy{
				MaxConcurrentRuns: 1,
				MaxTokensPerDay:   1000,
				MaxSpendUSDMicros: 500,
				UpdatedBy:         "owner",
			}); err != nil {
				t.Fatal(err)
			}

			// Concurrent reservations: at most 3 of 10 (each reserving 300 tokens / 150 micros) may succeed.
			var granted atomic.Int32
			var denied atomic.Int32
			var winMu sync.Mutex
			var winners []string
			var wg sync.WaitGroup
			for i := range 10 {
				wg.Add(1)
				go func(idx int) {
					defer wg.Done()
					id := fmt.Sprintf("res-%d", idx)
					_, err := s.ReserveUsage(ctx, UsageReservation{
						ID: id, RunID: "r1", WorkflowID: "wf",
						ReservedTokens: 300, ReservedUSDMicros: 150,
					})
					if err == nil {
						granted.Add(1)
						winMu.Lock()
						winners = append(winners, id)
						winMu.Unlock()
					} else if errors.Is(err, ErrBudgetExhausted) {
						denied.Add(1)
					} else {
						t.Errorf("unexpected reserve error: %v", err)
					}
				}(i)
			}
			wg.Wait()
			if granted.Load() != 3 || denied.Load() != 7 {
				t.Fatalf("expected 3 granted / 7 denied, got %d / %d", granted.Load(), denied.Load())
			}

			// Settle one as unpriced and verify summary reflects remaining capacity.
			if err := s.SettleUsage(ctx, winners[0], 200, 100, false); err != nil {
				summary, _ := s.GetBudgetSummary(ctx, time.Now().UTC())
				t.Fatalf("settle failed (%v); summary=%+v", err, summary)
			}
			summary, err := s.GetBudgetSummary(ctx, time.Now().UTC())
			if err != nil {
				t.Fatal(err)
			}
			if summary.UsedTokens != 200 || summary.ReservedTokens != 600 || summary.UnpricedCalls != 1 {
				t.Fatalf("unexpected budget summary: %+v", summary)
			}

			// Concurrent run quota enforced.
			now := time.Now().UTC()
			wf := WorkflowRecord{ID: "wf", Name: "WF", Status: "RUNNING", RunID: "run-active", CreatedAt: now, StartedAt: &now}
			if err := s.CreateRun(ctx, RunRecord{ID: wf.RunID, WorkflowID: wf.ID, Status: RunQueued, CreatedAt: now, Definition: Definition{Workflow: wf}}, nil, nil); err != nil {
				t.Fatal(err)
			}
			if err := s.StartRun(ctx, wf, nil); err != nil {
				t.Fatal(err)
			}
			if err := s.CheckRunQuota(ctx); !errors.Is(err, ErrBudgetExhausted) {
				t.Fatalf("expected ErrBudgetExhausted on concurrent run quota, got %v", err)
			}

			// InterruptRuns releases leftover RESERVED reservations.
			if _, err := s.ReserveUsage(ctx, UsageReservation{
				ID: "res-crash", RunID: wf.RunID, WorkflowID: wf.ID, ReservedTokens: 100, ReservedUSDMicros: 50,
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.InterruptRuns(ctx); err != nil {
				t.Fatal(err)
			}
			after, err := s.GetBudgetSummary(ctx, time.Now().UTC())
			if err != nil || after.ReservedTokens != 600 {
				t.Fatalf("interrupted run leaked reservation: %+v (%v)", after, err)
			}
		})
	}
}
