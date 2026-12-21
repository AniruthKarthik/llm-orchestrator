package store

import (
	"errors"
	"fmt"
	"net/url"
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
				dsn, err := url.Parse(postgresTestSchema(t))
				if err != nil {
					t.Fatal(err)
				}
				params := dsn.Query()
				params.Set("default_transaction_isolation", "repeatable read")
				dsn.RawQuery = params.Encode()
				pg, err := NewPostgresStore(ctx, dsn.String(), postgresTestMigrations)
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
			unpriced := UsageReservation{ID: "unknown-price", RunID: "r1", WorkflowID: "wf", ReservedTokens: 30}
			if _, err := s.ReserveUsage(ctx, unpriced); !errors.Is(err, ErrBudgetExhausted) {
				t.Fatalf("unpriced request bypassed the configured spend limit: %v", err)
			}
			unbounded := UsageReservation{ID: "unknown-tokens", RunID: "r1", WorkflowID: "wf", Priced: true, UnknownTokenBound: true}
			if _, err := s.ReserveUsage(ctx, unbounded); !errors.Is(err, ErrBudgetExhausted) {
				t.Fatalf("request with no token bound bypassed the configured daily token limit: %v", err)
			}
			free := UsageReservation{ID: "free", RunID: "r1", WorkflowID: "wf", ReservedTokens: 30, Priced: true}
			if _, err := s.ReserveUsage(ctx, free); err != nil {
				t.Fatalf("explicit zero price was rejected: %v", err)
			}
			if saved, err := s.ReserveUsage(ctx, free); err != nil || !saved.Priced {
				t.Fatalf("explicit zero price lost when reading the reservation: %+v (%v)", saved, err)
			}
			if err := s.ReleaseUsage(ctx, free.ID); err != nil {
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
						ReservedTokens: 300, ReservedUSDMicros: 150, Priced: true,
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
			if _, err := s.SetBudget(ctx, BudgetPolicy{MaxConcurrentRuns: 2, MaxTokensPerDay: 1000, MaxSpendUSDMicros: 500, UpdatedBy: "owner"}); err != nil {
				t.Fatal(err)
			}
			contenders := []struct {
				run, workflow, parent string
			}{
				{"child", wf.ID, wf.RunID},
				{"independent", "other-workflow", ""},
			}
			var queued []WorkflowRecord
			for _, contender := range contenders {
				candidate := WorkflowRecord{ID: contender.workflow, Name: contender.workflow, Status: RunRunning, RunID: contender.run, CreatedAt: now, StartedAt: &now}
				if err := s.CreateRun(ctx, RunRecord{ID: candidate.RunID, WorkflowID: candidate.ID, ParentID: contender.parent, Status: RunQueued, CreatedAt: now, Definition: Definition{Workflow: candidate}}, nil, nil); err != nil {
					t.Fatal(err)
				}
				queued = append(queued, candidate)
			}
			var startErrors [2]error
			start := make(chan struct{})
			for i, candidate := range queued {
				wg.Go(func() {
					<-start
					startErrors[i] = s.StartRun(ctx, candidate, nil)
				})
			}
			close(start)
			wg.Wait()
			winner, loser := 0, 1
			if startErrors[1] == nil {
				winner, loser = 1, 0
			}
			if startErrors[winner] != nil || !errors.Is(startErrors[loser], ErrBudgetExhausted) {
				t.Fatalf("expected exactly one start at the remaining slot, got %v", startErrors)
			}
			won := queued[winner]
			won.Status, won.FinishedAt = RunCompleted, &now
			if err := s.FinishRun(ctx, won, RunCompleted, ""); err != nil {
				t.Fatal(err)
			}
			if err := s.StartRun(ctx, queued[loser], nil); err != nil {
				t.Fatalf("denied run could not claim the released slot: %v", err)
			}

			// InterruptRuns releases leftover RESERVED reservations.
			if _, err := s.ReserveUsage(ctx, UsageReservation{
				ID: "res-crash", RunID: wf.RunID, WorkflowID: wf.ID, ReservedTokens: 100, ReservedUSDMicros: 50, Priced: true,
			}); err != nil {
				t.Fatal(err)
			}
			failed := queued[loser]
			for _, claim := range []WorkflowRecord{wf, failed} {
				if _, err := s.ReserveUsage(ctx, UsageReservation{
					ID: "metered-" + claim.RunID, RunID: claim.RunID, WorkflowID: claim.ID, ReservedTokens: 10, ReservedUSDMicros: 20,
					Priced: true, RetainOnFailure: true,
				}); err != nil {
					t.Fatal(err)
				}
			}
			failed.Status, failed.FinishedAt = RunFailed, &now
			if err := s.FinishRun(ctx, failed, RunFailed, "result unavailable"); err != nil {
				t.Fatal(err)
			}
			if _, err := s.InterruptRuns(ctx); err != nil {
				t.Fatal(err)
			}
			after, err := s.GetBudgetSummary(ctx, time.Now().UTC())
			if err != nil || after.ReservedTokens != 620 || after.ReservedUSDMicros != 340 {
				t.Fatalf("run cleanup did not preserve uncertain charges alongside existing reservations: %+v (%v)", after, err)
			}
			if _, err := s.SetBudget(ctx, BudgetPolicy{MaxTokensPerDay: 1000, UpdatedBy: "owner"}); err != nil {
				t.Fatal(err)
			}
			unpriced.RunID = ""
			if _, err := s.ReserveUsage(ctx, unpriced); err != nil {
				t.Fatalf("unpriced ad hoc usage without a spend limit was rejected: %v", err)
			}
			if err := s.SettleUsage(ctx, unpriced.ID, 20, 0, false); err != nil {
				t.Fatalf("ad hoc usage could not settle: %v", err)
			}
		})
	}
}
