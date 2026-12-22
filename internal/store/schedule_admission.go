package store

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

func (a ScheduleAdmission) identity(run RunRecord, sched ScheduleRecord) (AdmissionIdentity, error) {
	if !sched.UpdatedAt.Equal(a.ScheduleUpdatedAt) || sched.WorkflowID != run.WorkflowID ||
		sched.PollCursor != a.Delivery.CursorBefore {
		return AdmissionIdentity{}, ErrConflict
	}
	actor := sched.ExecutionIdentity
	if a.ManualActor != nil {
		actor = *a.ManualActor
	} else if !sched.Enabled || sched.NextRunAt == nil || !sched.NextRunAt.Equal(a.Delivery.ScheduledFor) {
		return AdmissionIdentity{}, ErrConflict
	}
	if actor.MemberID == "" || actor.MemberID != run.Definition.RequestedBy {
		return AdmissionIdentity{}, ErrAdmissionActor
	}
	return actor, nil
}

func (a ScheduleAdmission) delivery(runID string) ScheduleDelivery {
	d := a.Delivery
	d.RunID, d.Status = runID, DeliveryTriggered
	d.ScheduleUpdatedAt = &a.ScheduleUpdatedAt
	return d
}

func (m *MemoryStore) admitScheduleRun(run RunRecord, a ScheduleAdmission) error {
	sched, ok := m.schedules[a.Delivery.ScheduleID]
	if !ok {
		return ErrNotFound
	}
	actor, err := a.identity(run, sched)
	if err != nil {
		return err
	}
	if err := m.requireAdmissionActor(actor); err != nil {
		return err
	}
	return requireNewScheduleDelivery(m.insertScheduleDelivery(a.delivery(run.ID)))
}

func admitPostgresScheduleRun(ctx context.Context, tx pgx.Tx, run RunRecord, a ScheduleAdmission) error {
	sched, err := scanSchedule(tx.QueryRow(ctx, "SELECT "+scheduleColumns+" FROM schedules WHERE id=$1 FOR UPDATE", a.Delivery.ScheduleID))
	if err != nil {
		return err
	}
	actor, err := a.identity(run, sched)
	if err != nil {
		return err
	}
	if err := requirePostgresAdmissionActor(ctx, tx, actor); err != nil {
		return err
	}
	return requireNewScheduleDelivery(insertPostgresScheduleDelivery(ctx, tx, a.delivery(run.ID)))
}

func requireNewScheduleDelivery(inserted bool, err error) error {
	if err != nil {
		return err
	}
	if !inserted {
		return ErrConflict
	}
	return nil
}

// Schedule outcomes commit together with cadence and polling state. A stale
// outcome can still close its delivery without advancing a changed schedule.
func scheduleOutcomePatch(sched ScheduleRecord, d ScheduleDelivery, updatedAt time.Time, next *time.Time) (ScheduleStatePatch, bool) {
	if !sched.UpdatedAt.Equal(updatedAt) || (next != nil &&
		(!sched.Enabled || sched.NextRunAt == nil || !sched.NextRunAt.Equal(d.ScheduledFor))) {
		return ScheduleStatePatch{}, false
	}
	currentAdmission := d.ScheduleUpdatedAt == nil || sched.UpdatedAt.Equal(*d.ScheduleUpdatedAt)
	if next == nil && !currentAdmission {
		return ScheduleStatePatch{}, false
	}
	patch := ScheduleStatePatch{
		HasNextRun: next != nil, NextRunAt: next, LastRunAt: &d.ScheduledFor,
		LastStatus: d.Status, LastError: d.Error,
		SetCursor:  currentAdmission && d.Status == DeliveryCompleted && d.CursorAfter != "" && sched.PollCursor == d.CursorBefore,
		PollCursor: d.CursorAfter,
	}
	return patch, true
}

func (m *MemoryStore) CommitScheduleOutcome(ctx context.Context, d ScheduleDelivery, updatedAt time.Time, next *time.Time) error {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	sched, ok := m.schedules[d.ScheduleID]
	if !ok {
		return ErrNotFound
	}
	patch, updateState := scheduleOutcomePatch(sched, d, updatedAt, next)
	old, err := m.findScheduleDelivery(d.ScheduleID, d.ScheduledFor)
	switch {
	case errors.Is(err, ErrNotFound) && d.RunID == "" && updateState:
		if err := requireNewScheduleDelivery(m.insertScheduleDelivery(d)); err != nil {
			return err
		}
	case err != nil:
		return err
	case old.ID != d.ID || old.RunID != d.RunID:
		return ErrConflict
	case old.Status == DeliveryTriggered:
		old.Status, old.Error, old.CursorAfter = d.Status, d.Error, d.CursorAfter
		m.scheduleDeliveries[d.ID] = old
	case old.Status != d.Status:
		return ErrConflict
	}
	if updateState {
		applyScheduleState(&sched, patch)
		m.schedules[sched.ID] = sched
	}
	return nil
}

func (s *PostgresStore) CommitScheduleOutcome(ctx context.Context, d ScheduleDelivery, updatedAt time.Time, next *time.Time) (storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return s.writeTx(ctx, func(tx pgx.Tx) error {
		sched, err := scanSchedule(tx.QueryRow(ctx, "SELECT "+scheduleColumns+" FROM schedules WHERE id=$1 FOR UPDATE", d.ScheduleID))
		if err != nil {
			return err
		}
		patch, updateState := scheduleOutcomePatch(sched, d, updatedAt, next)
		old, err := scanScheduleDelivery(tx.QueryRow(ctx, "SELECT "+scheduleDeliveryColumns+" FROM schedule_deliveries WHERE schedule_id=$1 AND scheduled_for=$2 FOR UPDATE", d.ScheduleID, d.ScheduledFor))
		switch {
		case errors.Is(err, ErrNotFound) && d.RunID == "" && updateState:
			if err := requireNewScheduleDelivery(insertPostgresScheduleDelivery(ctx, tx, d)); err != nil {
				return err
			}
		case err != nil:
			return err
		case old.ID != d.ID || old.RunID != d.RunID:
			return ErrConflict
		case old.Status == DeliveryTriggered:
			if _, err := tx.Exec(ctx, "UPDATE schedule_deliveries SET status=$2,error=$3,cursor_after=$4 WHERE id=$1", d.ID, d.Status, d.Error, d.CursorAfter); err != nil {
				return err
			}
		case old.Status != d.Status:
			return ErrConflict
		}
		if updateState {
			return updatePostgresScheduleState(ctx, tx, sched.ID, patch)
		}
		return nil
	})
}

func (m *MemoryStore) PendingScheduleDeliveries(ctx context.Context, scheduleID string) ([]ScheduleDelivery, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var deliveries []ScheduleDelivery
	for _, d := range m.scheduleDeliveries {
		if (scheduleID == "" || d.ScheduleID == scheduleID) && d.Status == DeliveryTriggered && d.ScheduleUpdatedAt != nil {
			d.ScheduleUpdatedAt = copyTime(d.ScheduleUpdatedAt)
			deliveries = append(deliveries, d)
		}
	}
	slices.SortFunc(deliveries, func(a, b ScheduleDelivery) int { return a.ScheduledFor.Compare(b.ScheduledFor) })
	return deliveries, nil
}

func (s *PostgresStore) PendingScheduleDeliveries(ctx context.Context, scheduleID string) (_ []ScheduleDelivery, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rows, err := s.pool.Query(ctx, "SELECT "+scheduleDeliveryColumns+` FROM schedule_deliveries
		WHERE status='TRIGGERED' AND schedule_updated_at IS NOT NULL AND ($1='' OR schedule_id=$1) ORDER BY scheduled_for`, scheduleID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var deliveries []ScheduleDelivery
	for rows.Next() {
		d, err := scanScheduleDelivery(rows)
		if err != nil {
			return nil, err
		}
		deliveries = append(deliveries, d)
	}
	return deliveries, rows.Err()
}
