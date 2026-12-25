package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	ReservationReserved = "RESERVED"
	ReservationSettled  = "SETTLED"
	ReservationReleased = "RELEASED"
)

var ErrBudgetExhausted = fmt.Errorf("%w: workspace budget or quota exhausted", ErrConflict)

type BudgetPolicy struct {
	MaxConcurrentRuns int       `json:"maxConcurrentRuns"`
	MaxTokensPerDay   int64     `json:"maxTokensPerDay"`
	MaxSpendUSDMicros int64     `json:"maxSpendUsdMicros"`
	UpdatedBy         string    `json:"updatedBy,omitempty"`
	UpdatedAt         time.Time `json:"updatedAt,omitempty"`
}

type UsageReservation struct {
	ID                string    `json:"id"`
	RunID             string    `json:"runId"`
	WorkflowID        string    `json:"workflowId"`
	TaskID            string    `json:"taskId,omitempty"`
	Day               string    `json:"day"` // YYYY-MM-DD (UTC)
	ReservedTokens    int64     `json:"reservedTokens"`
	ActualTokens      int64     `json:"actualTokens"`
	ReservedUSDMicros int64     `json:"reservedUsdMicros"`
	ActualUSDMicros   int64     `json:"actualUsdMicros"`
	Priced            bool      `json:"priced"`
	UnknownTokenBound bool      `json:"-"`
	RetainOnFailure   bool      `json:"retainOnFailure,omitempty"`
	Status            string    `json:"status"`
	CreatedAt         time.Time `json:"createdAt"`
	UpdatedAt         time.Time `json:"updatedAt"`
}

type BudgetSummary struct {
	Policy            BudgetPolicy `json:"policy"`
	Day               string       `json:"day"`
	ActiveRuns        int          `json:"activeRuns"`
	UsedTokens        int64        `json:"usedTokens"`
	ReservedTokens    int64        `json:"reservedTokens"`
	UsedUSDMicros     int64        `json:"usedUsdMicros"`
	ReservedUSDMicros int64        `json:"reservedUsdMicros"`
	UnpricedCalls     int          `json:"unpricedCalls"`
}

type BudgetStore interface {
	SetBudget(context.Context, BudgetPolicy) (BudgetPolicy, error)
	GetBudgetSummary(context.Context, time.Time) (BudgetSummary, error)
	CheckRunQuota(context.Context) error
	ReserveUsage(context.Context, UsageReservation) (UsageReservation, error)
	SettleUsage(ctx context.Context, id string, actualTokens, actualUSDMicros int64, priced bool) error
	ReleaseUsage(ctx context.Context, id string) error
}

func validateBudgetPolicy(p BudgetPolicy) error {
	if p.MaxConcurrentRuns < 0 || p.MaxConcurrentRuns > 10000 {
		return fmt.Errorf("%w: maxConcurrentRuns must be between 0 and 10000", ErrInvalid)
	}
	if p.MaxTokensPerDay < 0 || p.MaxTokensPerDay > 1e15 {
		return fmt.Errorf("%w: maxTokensPerDay out of bounds", ErrInvalid)
	}
	if p.MaxSpendUSDMicros < 0 || p.MaxSpendUSDMicros > 1e15 {
		return fmt.Errorf("%w: maxSpendUsdMicros out of bounds", ErrInvalid)
	}
	return nil
}

func (p BudgetPolicy) validateUsageBounds(req UsageReservation) error {
	if p.MaxTokensPerDay > 0 && req.UnknownTokenBound {
		return fmt.Errorf("%w: a workspace token limit requires a configured token bound for this model operation", ErrBudgetExhausted)
	}
	if p.MaxSpendUSDMicros > 0 && !req.Priced {
		return fmt.Errorf("%w: a workspace spend limit requires configured model pricing for this operation", ErrBudgetExhausted)
	}
	return nil
}

func budgetDay(t time.Time) string {
	if t.IsZero() {
		t = time.Now().UTC()
	}
	return t.UTC().Format("2006-01-02")
}

func (m *MemoryStore) SetBudget(ctx context.Context, policy BudgetPolicy) (BudgetPolicy, error) {
	if err := validateBudgetPolicy(policy); err != nil {
		return BudgetPolicy{}, err
	}
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return BudgetPolicy{}, err
	}
	policy.UpdatedAt = time.Now().UTC()
	m.budget = policy
	return policy, nil
}

func (m *MemoryStore) budgetSummaryLocked(now time.Time) BudgetSummary {
	day := budgetDay(now)
	summary := BudgetSummary{Policy: m.budget, Day: day}
	for _, r := range m.runs {
		if r.record.Status == RunRunning {
			summary.ActiveRuns++
		}
	}
	for _, res := range m.reservations {
		if res.Day != day {
			continue
		}
		switch res.Status {
		case ReservationReserved:
			summary.ReservedTokens += res.ReservedTokens
			summary.ReservedUSDMicros += res.ReservedUSDMicros
		case ReservationSettled:
			summary.UsedTokens += res.ActualTokens
			summary.UsedUSDMicros += res.ActualUSDMicros
			if !res.Priced {
				summary.UnpricedCalls++
			}
		}
	}
	return summary
}

func (m *MemoryStore) GetBudgetSummary(ctx context.Context, now time.Time) (BudgetSummary, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return BudgetSummary{}, err
	}
	return m.budgetSummaryLocked(now), nil
}

func (m *MemoryStore) CheckRunQuota(ctx context.Context) error {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	return m.checkRunQuotaLocked("")
}

func (m *MemoryStore) checkRunQuotaLocked(claimingRunID string) error {
	if m.budget.MaxConcurrentRuns <= 0 {
		return nil
	}
	active := 0
	for _, entry := range m.runs {
		run := entry.record
		// An admitted chat run holds its slot until it starts or becomes terminal.
		if run.ID != claimingRunID && (run.Status == RunRunning ||
			(run.Status == RunQueued && strings.HasPrefix(run.ID, channelGoalRunPrefix))) {
			active++
		}
	}
	if active >= m.budget.MaxConcurrentRuns {
		return fmt.Errorf("%w: concurrent run limit %d reached", ErrBudgetExhausted, m.budget.MaxConcurrentRuns)
	}
	return nil
}

func (m *MemoryStore) ReserveUsage(ctx context.Context, req UsageReservation) (UsageReservation, error) {
	if req.ID == "" || req.WorkflowID == "" || req.ReservedTokens < 0 || req.ReservedUSDMicros < 0 {
		return UsageReservation{}, fmt.Errorf("%w: invalid usage reservation", ErrInvalid)
	}
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return UsageReservation{}, err
	}
	now := time.Now().UTC()
	if req.Day == "" {
		req.Day = budgetDay(now)
	}
	if existing, ok := m.reservations[req.ID]; ok {
		return existing, nil
	}
	if err := m.budget.validateUsageBounds(req); err != nil {
		return UsageReservation{}, err
	}
	summary := m.budgetSummaryLocked(now)
	if m.budget.MaxTokensPerDay > 0 && summary.UsedTokens+summary.ReservedTokens+req.ReservedTokens > m.budget.MaxTokensPerDay {
		return UsageReservation{}, fmt.Errorf("%w: daily token limit %d exceeded", ErrBudgetExhausted, m.budget.MaxTokensPerDay)
	}
	if m.budget.MaxSpendUSDMicros > 0 && summary.UsedUSDMicros+summary.ReservedUSDMicros+req.ReservedUSDMicros > m.budget.MaxSpendUSDMicros {
		return UsageReservation{}, fmt.Errorf("%w: daily spend limit exceeded", ErrBudgetExhausted)
	}
	req.Status = ReservationReserved
	req.CreatedAt = now
	req.UpdatedAt = now
	m.reservations[req.ID] = req
	return req, nil
}

func (m *MemoryStore) SettleUsage(ctx context.Context, id string, actualTokens, actualUSDMicros int64, priced bool) error {
	if actualTokens < 0 || actualUSDMicros < 0 {
		return fmt.Errorf("%w: negative usage", ErrInvalid)
	}
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	res, ok := m.reservations[id]
	if !ok {
		return ErrNotFound
	}
	if res.Status != ReservationReserved {
		return ErrConflict
	}
	res.Status = ReservationSettled
	res.ActualTokens = actualTokens
	res.ActualUSDMicros = actualUSDMicros
	res.Priced = priced
	res.UpdatedAt = time.Now().UTC()
	m.reservations[id] = res
	return nil
}

func (m *MemoryStore) ReleaseUsage(ctx context.Context, id string) error {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	res, ok := m.reservations[id]
	if !ok {
		return ErrNotFound
	}
	if res.Status != ReservationReserved {
		return nil
	}
	res.Status = ReservationReleased
	res.UpdatedAt = time.Now().UTC()
	m.reservations[id] = res
	return nil
}

func (s *PostgresStore) SetBudget(ctx context.Context, policy BudgetPolicy) (out BudgetPolicy, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	if err := validateBudgetPolicy(policy); err != nil {
		return BudgetPolicy{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	err := s.writeTx(ctx, func(tx pgx.Tx) error {
		now := time.Now().UTC()
		out = policy
		out.UpdatedAt = now
		_, err := tx.Exec(ctx, `INSERT INTO workspace_budget (id, max_concurrent_runs, max_tokens_per_day, max_spend_usd_micros, updated_by, updated_at)
			VALUES (1, $1, $2, $3, $4, $5)
			ON CONFLICT (id) DO UPDATE SET
				max_concurrent_runs=EXCLUDED.max_concurrent_runs,
				max_tokens_per_day=EXCLUDED.max_tokens_per_day,
				max_spend_usd_micros=EXCLUDED.max_spend_usd_micros,
				updated_by=EXCLUDED.updated_by,
				updated_at=EXCLUDED.updated_at`,
			policy.MaxConcurrentRuns, policy.MaxTokensPerDay, policy.MaxSpendUSDMicros, policy.UpdatedBy, now)
		return err
	})
	return out, err
}

func readBudgetPolicy(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, forUpdate bool) (BudgetPolicy, error) {
	query := `SELECT max_concurrent_runs, max_tokens_per_day, max_spend_usd_micros, updated_by, updated_at
		FROM workspace_budget WHERE id=1`
	if forUpdate {
		query += " FOR UPDATE"
	}
	var p BudgetPolicy
	err := q.QueryRow(ctx, query).Scan(&p.MaxConcurrentRuns, &p.MaxTokensPerDay, &p.MaxSpendUSDMicros, &p.UpdatedBy, &p.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return BudgetPolicy{}, nil
	}
	return p, err
}

func lockBudgetPolicy(ctx context.Context, tx pgx.Tx) (BudgetPolicy, error) {
	// Admission and usage reservation must also serialize with the first policy write.
	if _, err := tx.Exec(ctx, "INSERT INTO workspace_budget (id) VALUES (1) ON CONFLICT (id) DO NOTHING"); err != nil {
		return BudgetPolicy{}, err
	}
	return readBudgetPolicy(ctx, tx, true)
}

func (s *PostgresStore) writeBudgetTx(ctx context.Context, fn func(pgx.Tx) error) error {
	// Statements after the row lock must see claims committed by the previous holder.
	return s.writeTxWithOptions(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, fn)
}

func (s *PostgresStore) GetBudgetSummary(ctx context.Context, now time.Time) (summary BudgetSummary, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	day := budgetDay(now)
	summary.Day = day
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		policy, err := readBudgetPolicy(ctx, tx, false)
		if err != nil {
			return err
		}
		summary.Policy = policy
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM execution_runs WHERE status='RUNNING'").Scan(&summary.ActiveRuns); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT
				COALESCE(sum(actual_tokens) FILTER (WHERE status='SETTLED'), 0),
				COALESCE(sum(reserved_tokens) FILTER (WHERE status='RESERVED'), 0),
				COALESCE(sum(actual_usd_micros) FILTER (WHERE status='SETTLED'), 0),
				COALESCE(sum(reserved_usd_micros) FILTER (WHERE status='RESERVED'), 0),
				count(*) FILTER (WHERE status='SETTLED' AND NOT priced)
			FROM usage_reservations WHERE day=$1::date`, day).
			Scan(&summary.UsedTokens, &summary.ReservedTokens, &summary.UsedUSDMicros, &summary.ReservedUSDMicros, &summary.UnpricedCalls)
	})
	return summary, err
}

func (s *PostgresStore) CheckRunQuota(ctx context.Context) (storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return s.writeTx(ctx, func(tx pgx.Tx) error {
		policy, err := readBudgetPolicy(ctx, tx, false)
		if err != nil {
			return err
		}
		return checkPostgresRunQuota(ctx, tx, policy.MaxConcurrentRuns, "")
	})
}

func checkPostgresRunQuota(ctx context.Context, tx pgx.Tx, limit int, claimingRunID string) error {
	if limit <= 0 {
		return nil
	}
	var active int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM execution_runs
		WHERE id<>$1 AND (status='RUNNING' OR (status='QUEUED' AND id LIKE $2))`,
		claimingRunID, channelGoalRunPrefix+"%").Scan(&active); err != nil {
		return err
	}
	if active >= limit {
		return fmt.Errorf("%w: concurrent run limit %d reached", ErrBudgetExhausted, limit)
	}
	return nil
}

func (s *PostgresStore) ReserveUsage(ctx context.Context, req UsageReservation) (out UsageReservation, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	if req.ID == "" || req.WorkflowID == "" || req.ReservedTokens < 0 || req.ReservedUSDMicros < 0 {
		return UsageReservation{}, fmt.Errorf("%w: invalid usage reservation", ErrInvalid)
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	err := s.writeBudgetTx(ctx, func(tx pgx.Tx) error {
		policy, err := lockBudgetPolicy(ctx, tx)
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		if req.Day == "" {
			req.Day = budgetDay(now)
		}
		var existing UsageReservation
		var day time.Time
		err = tx.QueryRow(ctx, `SELECT id, run_id, workflow_id, task_id, day, reserved_tokens, actual_tokens, reserved_usd_micros, actual_usd_micros, priced, retain_on_failure, status, created_at, updated_at
			FROM usage_reservations WHERE id=$1`, req.ID).Scan(
			&existing.ID, &existing.RunID, &existing.WorkflowID, &existing.TaskID, &day,
			&existing.ReservedTokens, &existing.ActualTokens, &existing.ReservedUSDMicros, &existing.ActualUSDMicros,
			&existing.Priced, &existing.RetainOnFailure, &existing.Status, &existing.CreatedAt, &existing.UpdatedAt,
		)
		if err == nil {
			existing.Day = day.UTC().Format("2006-01-02")
			out = existing
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err := policy.validateUsageBounds(req); err != nil {
			return err
		}
		var usedTokens, reservedTokens, usedMicros, reservedMicros int64
		if err := tx.QueryRow(ctx, `SELECT
				COALESCE(sum(actual_tokens) FILTER (WHERE status='SETTLED'), 0),
				COALESCE(sum(reserved_tokens) FILTER (WHERE status='RESERVED'), 0),
				COALESCE(sum(actual_usd_micros) FILTER (WHERE status='SETTLED'), 0),
				COALESCE(sum(reserved_usd_micros) FILTER (WHERE status='RESERVED'), 0)
			FROM usage_reservations WHERE day=$1::date`, req.Day).
			Scan(&usedTokens, &reservedTokens, &usedMicros, &reservedMicros); err != nil {
			return err
		}
		if policy.MaxTokensPerDay > 0 && usedTokens+reservedTokens+req.ReservedTokens > policy.MaxTokensPerDay {
			return fmt.Errorf("%w: daily token limit %d exceeded", ErrBudgetExhausted, policy.MaxTokensPerDay)
		}
		if policy.MaxSpendUSDMicros > 0 && usedMicros+reservedMicros+req.ReservedUSDMicros > policy.MaxSpendUSDMicros {
			return fmt.Errorf("%w: daily spend limit exceeded", ErrBudgetExhausted)
		}
		req.Status = ReservationReserved
		req.CreatedAt = now
		req.UpdatedAt = now
		if _, err := tx.Exec(ctx, `INSERT INTO usage_reservations
			(id, run_id, workflow_id, task_id, day, reserved_tokens, reserved_usd_micros, priced, retain_on_failure, status, created_at, updated_at)
			VALUES ($1,$2,$3,$4,$5::date,$6,$7,$8,$9,'RESERVED',$10,$10)`,
			req.ID, req.RunID, req.WorkflowID, req.TaskID, req.Day, req.ReservedTokens, req.ReservedUSDMicros, req.Priced, req.RetainOnFailure, now); err != nil {
			return err
		}
		out = req
		return nil
	})
	return out, err
}

func (s *PostgresStore) SettleUsage(ctx context.Context, id string, actualTokens, actualUSDMicros int64, priced bool) (storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	if actualTokens < 0 || actualUSDMicros < 0 {
		return fmt.Errorf("%w: negative usage", ErrInvalid)
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return s.writeTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE usage_reservations
			SET status='SETTLED', actual_tokens=$2, actual_usd_micros=$3, priced=$4, updated_at=$5
			WHERE id=$1 AND status='RESERVED'`, id, actualTokens, actualUSDMicros, priced, time.Now().UTC())
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			var exists bool
			if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT FROM usage_reservations WHERE id=$1)", id).Scan(&exists); err != nil {
				return err
			}
			if exists {
				return ErrConflict
			}
			return ErrNotFound
		}
		return nil
	})
}

func (s *PostgresStore) ReleaseUsage(ctx context.Context, id string) (storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return s.writeTx(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE usage_reservations SET status='RELEASED', updated_at=$2
			WHERE id=$1 AND status='RESERVED'`, id, time.Now().UTC())
		return err
	})
}
