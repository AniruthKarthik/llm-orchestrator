package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	ScheduleKindCron     = "cron"
	ScheduleKindInterval = "interval"

	MissedSkip       = "skip"
	MissedCatchUpOne = "catch_up_one"
	MissedCatchUpAll = "catch_up_all"

	ScheduleOverlapSkip  = "skip"
	ScheduleOverlapQueue = "queue"

	DeliveryTriggered      = "TRIGGERED"
	DeliverySkippedOverlap = "SKIPPED_OVERLAP"
	DeliverySkippedMissed  = "SKIPPED_MISSED"
	DeliveryCompleted      = "COMPLETED"
	DeliveryFailed         = "FAILED"
)

type ScheduleRecord struct {
	ID                string            `json:"id"`
	WorkflowID        string            `json:"workflowId"`
	Name              string            `json:"name"`
	Kind              string            `json:"kind"`
	CronExpr          string            `json:"cronExpr,omitempty"`
	IntervalSeconds   int               `json:"intervalSeconds,omitempty"`
	Timezone          string            `json:"timezone"`
	Enabled           bool              `json:"enabled"`
	MissedPolicy      string            `json:"missedPolicy"`
	OverlapPolicy     string            `json:"overlapPolicy"`
	Input             map[string]any    `json:"input,omitempty"`
	PollCursor        string            `json:"pollCursor,omitempty"`
	NextRunAt         *time.Time        `json:"nextRunAt,omitempty"`
	LastRunAt         *time.Time        `json:"lastRunAt,omitempty"`
	LastStatus        string            `json:"lastStatus,omitempty"`
	LastError         string            `json:"lastError,omitempty"`
	CreatedBy         string            `json:"createdBy,omitempty"`
	CreatedAt         time.Time         `json:"createdAt"`
	UpdatedAt         time.Time         `json:"updatedAt"`
	ExecutionIdentity AdmissionIdentity `json:"-"`
	KeepCadence       bool              `json:"-"`
}

type ScheduleStatePatch struct {
	HasNextRun bool
	NextRunAt  *time.Time
	LastRunAt  *time.Time
	LastStatus string
	LastError  string
	SetCursor  bool
	PollCursor string
	HasEnabled bool
	Enabled    bool
}

type ScheduleDelivery struct {
	ID                string     `json:"id"`
	ScheduleID        string     `json:"scheduleId"`
	ScheduledFor      time.Time  `json:"scheduledFor"`
	RunID             string     `json:"runId,omitempty"`
	Status            string     `json:"status"`
	Error             string     `json:"error,omitempty"`
	CursorBefore      string     `json:"cursorBefore,omitempty"`
	CursorAfter       string     `json:"cursorAfter,omitempty"`
	CreatedAt         time.Time  `json:"createdAt"`
	ScheduleUpdatedAt *time.Time `json:"-"`
}

type ScheduleAdmission struct {
	Delivery          ScheduleDelivery
	ScheduleUpdatedAt time.Time
	ManualActor       *AdmissionIdentity
}

type ScheduleStore interface {
	PutSchedule(ctx context.Context, rec ScheduleRecord) (ScheduleRecord, error)
	GetSchedule(ctx context.Context, id string) (ScheduleRecord, error)
	ListSchedules(ctx context.Context) ([]ScheduleRecord, error)
	DeleteSchedule(ctx context.Context, id string) error
	UpdateScheduleState(ctx context.Context, id string, patch ScheduleStatePatch) error
	RecordScheduleDelivery(ctx context.Context, d ScheduleDelivery) (bool, error)
	UpdateScheduleDelivery(ctx context.Context, id, runID, status, errMsg, cursorAfter string) error
	GetScheduleDelivery(ctx context.Context, scheduleID string, slot time.Time) (ScheduleDelivery, error)
	CommitScheduleOutcome(ctx context.Context, d ScheduleDelivery, updatedAt time.Time, next *time.Time) error
	PendingScheduleDeliveries(ctx context.Context, scheduleID string) ([]ScheduleDelivery, error)
	ListScheduleDeliveries(ctx context.Context, scheduleID string, limit int) ([]ScheduleDelivery, error)
}

func validateSchedule(rec *ScheduleRecord) ([]byte, error) {
	rec.ID = strings.TrimSpace(rec.ID)
	rec.WorkflowID = strings.TrimSpace(rec.WorkflowID)
	if rec.ID == "" || len(rec.ID) > 128 || strings.ContainsAny(rec.ID, " \r\n\t\x00/") {
		return nil, fmt.Errorf("%w: invalid schedule id", ErrInvalid)
	}
	if rec.WorkflowID == "" || len(rec.WorkflowID) > 128 {
		return nil, fmt.Errorf("%w: workflowId is required", ErrInvalid)
	}
	rec.Kind = strings.ToLower(strings.TrimSpace(rec.Kind))
	switch rec.Kind {
	case ScheduleKindCron:
		rec.CronExpr = strings.TrimSpace(rec.CronExpr)
		if rec.CronExpr == "" {
			return nil, fmt.Errorf("%w: cronExpr is required for cron schedules", ErrInvalid)
		}
		rec.IntervalSeconds = 0
	case ScheduleKindInterval:
		if rec.IntervalSeconds < 1 {
			return nil, fmt.Errorf("%w: intervalSeconds must be >= 1", ErrInvalid)
		}
		rec.CronExpr = ""
	default:
		return nil, fmt.Errorf("%w: invalid schedule kind %q", ErrInvalid, rec.Kind)
	}
	rec.Timezone = strings.TrimSpace(rec.Timezone)
	if rec.Timezone == "" {
		rec.Timezone = "UTC"
	}
	if _, err := time.LoadLocation(rec.Timezone); err != nil {
		return nil, fmt.Errorf("%w: invalid IANA timezone %q", ErrInvalid, rec.Timezone)
	}
	rec.MissedPolicy = strings.ToLower(strings.TrimSpace(rec.MissedPolicy))
	if rec.MissedPolicy == "" {
		rec.MissedPolicy = MissedSkip
	}
	switch rec.MissedPolicy {
	case MissedSkip, MissedCatchUpOne, MissedCatchUpAll:
	default:
		return nil, fmt.Errorf("%w: invalid missedPolicy %q", ErrInvalid, rec.MissedPolicy)
	}
	rec.OverlapPolicy = strings.ToLower(strings.TrimSpace(rec.OverlapPolicy))
	if rec.OverlapPolicy == "" {
		rec.OverlapPolicy = ScheduleOverlapSkip
	}
	switch rec.OverlapPolicy {
	case ScheduleOverlapSkip, ScheduleOverlapQueue:
	default:
		return nil, fmt.Errorf("%w: invalid overlapPolicy %q (supported: skip, queue)", ErrInvalid, rec.OverlapPolicy)
	}
	if rec.Input == nil {
		rec.Input = map[string]any{}
	}
	raw, err := json.Marshal(rec.Input)
	if err != nil {
		return nil, fmt.Errorf("%w: schedule input must be JSON-serializable", ErrInvalid)
	}
	return raw, nil
}

func cloneSchedule(rec ScheduleRecord) ScheduleRecord {
	rec.KeepCadence = false
	rec.NextRunAt = copyTime(rec.NextRunAt)
	rec.LastRunAt = copyTime(rec.LastRunAt)
	if rec.Input != nil {
		raw, _ := json.Marshal(rec.Input)
		var cp map[string]any
		_ = json.Unmarshal(raw, &cp)
		rec.Input = cp
	}
	return rec
}

func (m *MemoryStore) PutSchedule(ctx context.Context, rec ScheduleRecord) (ScheduleRecord, error) {
	if _, err := validateSchedule(&rec); err != nil {
		return ScheduleRecord{}, err
	}
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return ScheduleRecord{}, err
	}
	now := time.Now().UTC()
	if prev, ok := m.schedules[rec.ID]; ok {
		rec.CreatedAt = prev.CreatedAt
		rec.CreatedBy = prev.CreatedBy
		if rec.KeepCadence && prev.NextRunAt != nil && rec.WorkflowID == prev.WorkflowID && rec.Kind == prev.Kind &&
			rec.CronExpr == prev.CronExpr && rec.IntervalSeconds == prev.IntervalSeconds && rec.Timezone == prev.Timezone &&
			rec.Enabled == prev.Enabled {
			rec.NextRunAt = copyTime(prev.NextRunAt)
		}
		if rec.ExecutionIdentity.MemberID == "" {
			rec.ExecutionIdentity = prev.ExecutionIdentity
		}
		if rec.PollCursor == "" {
			rec.PollCursor = prev.PollCursor
		}
		if rec.LastRunAt == nil {
			rec.LastRunAt = copyTime(prev.LastRunAt)
		}
		if rec.LastStatus == "" {
			rec.LastStatus = prev.LastStatus
			rec.LastError = prev.LastError
		}
	} else {
		rec.CreatedAt = now
	}
	rec.UpdatedAt = now
	m.schedules[rec.ID] = cloneSchedule(rec)
	return cloneSchedule(rec), nil
}

func (m *MemoryStore) GetSchedule(ctx context.Context, id string) (ScheduleRecord, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return ScheduleRecord{}, err
	}
	rec, ok := m.schedules[strings.TrimSpace(id)]
	if !ok {
		return ScheduleRecord{}, ErrNotFound
	}
	return cloneSchedule(rec), nil
}

func (m *MemoryStore) ListSchedules(ctx context.Context) ([]ScheduleRecord, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := make([]ScheduleRecord, 0, len(m.schedules))
	for _, rec := range m.schedules {
		out = append(out, cloneSchedule(rec))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (m *MemoryStore) DeleteSchedule(ctx context.Context, id string) error {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	id = strings.TrimSpace(id)
	if _, ok := m.schedules[id]; !ok {
		return ErrNotFound
	}
	delete(m.schedules, id)
	for did, d := range m.scheduleDeliveries {
		if d.ScheduleID == id {
			delete(m.scheduleDeliveries, did)
		}
	}
	return nil
}

func (m *MemoryStore) UpdateScheduleState(ctx context.Context, id string, patch ScheduleStatePatch) error {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	rec, ok := m.schedules[strings.TrimSpace(id)]
	if !ok {
		return ErrNotFound
	}
	applyScheduleState(&rec, patch)
	m.schedules[rec.ID] = rec
	return nil
}

func applyScheduleState(rec *ScheduleRecord, patch ScheduleStatePatch) {
	if patch.HasNextRun {
		rec.NextRunAt = copyTime(patch.NextRunAt)
	}
	if patch.LastRunAt != nil {
		rec.LastRunAt = copyTime(patch.LastRunAt)
	}
	if patch.LastStatus != "" {
		rec.LastStatus = patch.LastStatus
		rec.LastError = patch.LastError
	}
	if patch.SetCursor {
		rec.PollCursor = patch.PollCursor
	}
	if patch.HasEnabled {
		rec.Enabled = patch.Enabled
	}
	rec.UpdatedAt = time.Now().UTC()
}

func (m *MemoryStore) RecordScheduleDelivery(ctx context.Context, d ScheduleDelivery) (bool, error) {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if _, ok := m.schedules[d.ScheduleID]; !ok {
		return false, ErrNotFound
	}
	return m.insertScheduleDelivery(d)
}

func (m *MemoryStore) insertScheduleDelivery(d ScheduleDelivery) (bool, error) {
	if _, err := m.findScheduleDelivery(d.ScheduleID, d.ScheduledFor); err == nil {
		return false, nil
	}
	if _, exists := m.scheduleDeliveries[d.ID]; exists {
		return false, ErrConflict
	}
	d.ScheduledFor = d.ScheduledFor.UTC()
	d.ScheduleUpdatedAt = copyTime(d.ScheduleUpdatedAt)
	if d.CreatedAt.IsZero() {
		d.CreatedAt = time.Now().UTC()
	}
	m.scheduleDeliveries[d.ID] = d
	return true, nil
}

func (m *MemoryStore) findScheduleDelivery(scheduleID string, slot time.Time) (ScheduleDelivery, error) {
	for _, d := range m.scheduleDeliveries {
		if d.ScheduleID == scheduleID && d.ScheduledFor.Equal(slot) {
			d.ScheduleUpdatedAt = copyTime(d.ScheduleUpdatedAt)
			return d, nil
		}
	}
	return ScheduleDelivery{}, ErrNotFound
}

func (m *MemoryStore) GetScheduleDelivery(ctx context.Context, scheduleID string, slot time.Time) (ScheduleDelivery, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return ScheduleDelivery{}, err
	}
	return m.findScheduleDelivery(scheduleID, slot)
}

func (m *MemoryStore) UpdateScheduleDelivery(ctx context.Context, id, runID, status, errMsg, cursorAfter string) error {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	d, ok := m.scheduleDeliveries[id]
	if !ok {
		return ErrNotFound
	}
	if runID != "" {
		d.RunID = runID
	}
	if status != "" {
		d.Status = status
	}
	d.Error = errMsg
	if cursorAfter != "" {
		d.CursorAfter = cursorAfter
	}
	m.scheduleDeliveries[id] = d
	return nil
}

func (m *MemoryStore) ListScheduleDeliveries(ctx context.Context, scheduleID string, limit int) ([]ScheduleDelivery, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	out := []ScheduleDelivery{}
	for _, d := range m.scheduleDeliveries {
		if scheduleID == "" || d.ScheduleID == scheduleID {
			d.ScheduleUpdatedAt = copyTime(d.ScheduleUpdatedAt)
			out = append(out, d)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].ScheduledFor.Equal(out[j].ScheduledFor) {
			return out[i].ScheduledFor.After(out[j].ScheduledFor)
		}
		return out[i].ID < out[j].ID
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

const scheduleColumns = "id, workflow_id, name, kind, cron_expr, interval_seconds, timezone, enabled, missed_policy, overlap_policy, input, poll_cursor, next_run_at, last_run_at, last_status, last_error, created_by, created_at, updated_at, execution_actor, execution_actor_digest"

func scanSchedule(row pgx.Row) (ScheduleRecord, error) {
	var rec ScheduleRecord
	var raw []byte
	if err := row.Scan(
		&rec.ID, &rec.WorkflowID, &rec.Name, &rec.Kind, &rec.CronExpr, &rec.IntervalSeconds,
		&rec.Timezone, &rec.Enabled, &rec.MissedPolicy, &rec.OverlapPolicy, &raw,
		&rec.PollCursor, &rec.NextRunAt, &rec.LastRunAt, &rec.LastStatus, &rec.LastError,
		&rec.CreatedBy, &rec.CreatedAt, &rec.UpdatedAt, &rec.ExecutionIdentity.MemberID, &rec.ExecutionIdentity.KeyDigest,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ScheduleRecord{}, ErrNotFound
		}
		return ScheduleRecord{}, err
	}
	_ = json.Unmarshal(raw, &rec.Input)
	return rec, nil
}

func (s *PostgresStore) PutSchedule(ctx context.Context, rec ScheduleRecord) (_ ScheduleRecord, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	raw, err := validateSchedule(&rec)
	if err != nil {
		return ScheduleRecord{}, err
	}
	now := time.Now().UTC()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var saved ScheduleRecord
	err = s.writeTx(ctx, func(tx pgx.Tx) error {
		saved, err = scanSchedule(tx.QueryRow(ctx, `INSERT INTO schedules
			(`+scheduleColumns+`)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11::jsonb,$12,$13,$14,$15,$16,$17,$18,$18,$19,$20)
			ON CONFLICT (id) DO UPDATE SET
				workflow_id=EXCLUDED.workflow_id,
				name=EXCLUDED.name,
				kind=EXCLUDED.kind,
				cron_expr=EXCLUDED.cron_expr,
				interval_seconds=EXCLUDED.interval_seconds,
				timezone=EXCLUDED.timezone,
				enabled=EXCLUDED.enabled,
				missed_policy=EXCLUDED.missed_policy,
				overlap_policy=EXCLUDED.overlap_policy,
				input=EXCLUDED.input,
				poll_cursor=CASE WHEN EXCLUDED.poll_cursor='' THEN schedules.poll_cursor ELSE EXCLUDED.poll_cursor END,
				next_run_at=CASE WHEN $21 AND schedules.next_run_at IS NOT NULL
					AND (EXCLUDED.workflow_id, EXCLUDED.kind, EXCLUDED.cron_expr, EXCLUDED.interval_seconds, EXCLUDED.timezone, EXCLUDED.enabled) =
					    (schedules.workflow_id, schedules.kind, schedules.cron_expr, schedules.interval_seconds, schedules.timezone, schedules.enabled)
					THEN schedules.next_run_at ELSE EXCLUDED.next_run_at END,
				execution_actor=COALESCE(NULLIF(EXCLUDED.execution_actor,''), schedules.execution_actor),
				execution_actor_digest=CASE WHEN EXCLUDED.execution_actor='' THEN schedules.execution_actor_digest ELSE EXCLUDED.execution_actor_digest END,
				updated_at=EXCLUDED.updated_at
			RETURNING `+scheduleColumns,
			rec.ID, rec.WorkflowID, rec.Name, rec.Kind, rec.CronExpr, rec.IntervalSeconds, rec.Timezone,
			rec.Enabled, rec.MissedPolicy, rec.OverlapPolicy, raw, rec.PollCursor, rec.NextRunAt, rec.LastRunAt,
			rec.LastStatus, rec.LastError, rec.CreatedBy, now, rec.ExecutionIdentity.MemberID, rec.ExecutionIdentity.KeyDigest, rec.KeepCadence))
		return err
	})
	return saved, err
}

func (s *PostgresStore) GetSchedule(ctx context.Context, id string) (_ ScheduleRecord, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return scanSchedule(s.pool.QueryRow(ctx, `SELECT `+scheduleColumns+` FROM schedules WHERE id=$1`, strings.TrimSpace(id)))
}

func (s *PostgresStore) ListSchedules(ctx context.Context) (_ []ScheduleRecord, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rows, err := s.pool.Query(ctx, `SELECT `+scheduleColumns+` FROM schedules ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ScheduleRecord{}
	for rows.Next() {
		rec, err := scanSchedule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

func (s *PostgresStore) DeleteSchedule(ctx context.Context, id string) (storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return s.writeTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM schedules WHERE id=$1`, strings.TrimSpace(id))
		if err == nil && tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return err
	})
}

func (s *PostgresStore) UpdateScheduleState(ctx context.Context, id string, patch ScheduleStatePatch) (storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return s.writeTx(ctx, func(tx pgx.Tx) error {
		return updatePostgresScheduleState(ctx, tx, id, patch)
	})
}

func updatePostgresScheduleState(ctx context.Context, tx pgx.Tx, id string, patch ScheduleStatePatch) error {
	tag, err := tx.Exec(ctx, `UPDATE schedules SET
		next_run_at = CASE WHEN $2 THEN $3 ELSE next_run_at END,
		last_run_at = COALESCE($4, last_run_at),
		last_status = CASE WHEN $5='' THEN last_status ELSE $5 END,
		last_error  = CASE WHEN $5='' THEN last_error ELSE $6 END,
		poll_cursor = CASE WHEN $7 THEN $8 ELSE poll_cursor END,
		enabled     = CASE WHEN $9 THEN $10 ELSE enabled END,
		updated_at  = $11
		WHERE id=$1`,
		strings.TrimSpace(id), patch.HasNextRun, patch.NextRunAt, patch.LastRunAt,
		patch.LastStatus, patch.LastError, patch.SetCursor, patch.PollCursor,
		patch.HasEnabled, patch.Enabled, time.Now().UTC())
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

func (s *PostgresStore) RecordScheduleDelivery(ctx context.Context, d ScheduleDelivery) (_ bool, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var fresh bool
	err := s.writeTx(ctx, func(tx pgx.Tx) error {
		var err error
		fresh, err = insertPostgresScheduleDelivery(ctx, tx, d)
		return err
	})
	return fresh, err
}

func insertPostgresScheduleDelivery(ctx context.Context, tx pgx.Tx, d ScheduleDelivery) (bool, error) {
	if d.CreatedAt.IsZero() {
		d.CreatedAt = time.Now().UTC()
	}
	tag, err := tx.Exec(ctx, `INSERT INTO schedule_deliveries
		(`+scheduleDeliveryColumns+`)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
		ON CONFLICT (schedule_id, scheduled_for) DO NOTHING`,
		d.ID, d.ScheduleID, d.ScheduledFor.UTC(), d.RunID, d.Status, d.Error, d.CursorBefore, d.CursorAfter, d.CreatedAt, d.ScheduleUpdatedAt)
	return tag.RowsAffected() == 1, err
}

const scheduleDeliveryColumns = "id, schedule_id, scheduled_for, run_id, status, error, cursor_before, cursor_after, created_at, schedule_updated_at"

func scanScheduleDelivery(row pgx.Row) (ScheduleDelivery, error) {
	var d ScheduleDelivery
	err := row.Scan(&d.ID, &d.ScheduleID, &d.ScheduledFor, &d.RunID, &d.Status, &d.Error, &d.CursorBefore, &d.CursorAfter, &d.CreatedAt, &d.ScheduleUpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrNotFound
	}
	return d, err
}

func (s *PostgresStore) GetScheduleDelivery(ctx context.Context, scheduleID string, slot time.Time) (_ ScheduleDelivery, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return scanScheduleDelivery(s.pool.QueryRow(ctx, "SELECT "+scheduleDeliveryColumns+" FROM schedule_deliveries WHERE schedule_id=$1 AND scheduled_for=$2", scheduleID, slot))
}

func (s *PostgresStore) UpdateScheduleDelivery(ctx context.Context, id, runID, status, errMsg, cursorAfter string) (storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return s.writeTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE schedule_deliveries SET
			run_id = CASE WHEN $2='' THEN run_id ELSE $2 END,
			status = CASE WHEN $3='' THEN status ELSE $3 END,
			error = $4,
			cursor_after = CASE WHEN $5='' THEN cursor_after ELSE $5 END
			WHERE id=$1`, id, runID, status, errMsg, cursorAfter)
		if err == nil && tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return err
	})
}

func (s *PostgresStore) ListScheduleDeliveries(ctx context.Context, scheduleID string, limit int) (_ []ScheduleDelivery, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rows, err := s.pool.Query(ctx, `SELECT `+scheduleDeliveryColumns+` FROM schedule_deliveries
		WHERE ($1='' OR schedule_id=$1)
		ORDER BY scheduled_for DESC, id ASC LIMIT $2`, strings.TrimSpace(scheduleID), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ScheduleDelivery{}
	for rows.Next() {
		d, err := scanScheduleDelivery(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}
