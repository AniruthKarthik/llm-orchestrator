package store

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	TriggerStatusDispatched = "DISPATCHED"
	TriggerStatusFailed     = "FAILED"
	TriggerStatusRejected   = "REJECTED"
	TriggerStatusDuplicate  = "DUPLICATE"
)

type EventTrigger struct {
	ID                    string     `json:"id"`
	Name                  string     `json:"name"`
	Source                string     `json:"source"`
	EventType             string     `json:"eventType,omitempty"`
	WorkflowID            string     `json:"workflowId"`
	SecretRef             string     `json:"secretRef"`
	Enabled               bool       `json:"enabled"`
	Cursor                string     `json:"cursor,omitempty"`
	SubscriptionID        string     `json:"subscriptionId,omitempty"`
	SubscriptionExpiresAt *time.Time `json:"subscriptionExpiresAt,omitempty"`
	MaxSkewSeconds        int        `json:"maxSkewSeconds"`
	CreatedBy             string     `json:"createdBy,omitempty"`
	CreatedAt             time.Time  `json:"createdAt"`
	UpdatedAt             time.Time  `json:"updatedAt"`
}

type TriggerDelivery struct {
	ID         string    `json:"id"`
	TriggerID  string    `json:"triggerId"`
	Source     string    `json:"source"`
	DeliveryID string    `json:"deliveryId"`
	EventType  string    `json:"eventType,omitempty"`
	RunID      string    `json:"runId,omitempty"`
	Status     string    `json:"status"`
	Error      string    `json:"error,omitempty"`
	ReceivedAt time.Time `json:"receivedAt"`
}

type EventTriggerStore interface {
	PutEventTrigger(ctx context.Context, t EventTrigger) (EventTrigger, error)
	GetEventTrigger(ctx context.Context, id string) (EventTrigger, error)
	ListEventTriggers(ctx context.Context, source string) ([]EventTrigger, error)
	DeleteEventTrigger(ctx context.Context, id string) error
	UpdateTriggerCursorAndSubscription(ctx context.Context, id, cursor, subID string, subExpiresAt *time.Time) error
	RecordTriggerDelivery(ctx context.Context, d TriggerDelivery) (bool, error)
	UpdateTriggerDelivery(ctx context.Context, id, runID, status, errMsg string) error
	ListTriggerDeliveries(ctx context.Context, triggerID, status string, limit int) ([]TriggerDelivery, error)
}

func validTriggerSource(source string) bool {
	switch source {
	case "webhook", "gmail", "imap", "slack", "discord", "whatsapp", "drive", "calendar", "api":
		return true
	}
	return false
}

func validateEventTrigger(t *EventTrigger) error {
	t.ID = strings.TrimSpace(t.ID)
	t.WorkflowID = strings.TrimSpace(t.WorkflowID)
	t.Source = strings.ToLower(strings.TrimSpace(t.Source))
	t.SecretRef = strings.TrimSpace(t.SecretRef)
	t.EventType = strings.TrimSpace(t.EventType)
	if t.ID == "" || len(t.ID) > 128 || strings.ContainsAny(t.ID, " \r\n\t\x00/") {
		return fmt.Errorf("%w: invalid trigger id", ErrInvalid)
	}
	if !validTriggerSource(t.Source) {
		return fmt.Errorf("%w: unsupported trigger source %q", ErrInvalid, t.Source)
	}
	if t.WorkflowID == "" || len(t.WorkflowID) > 128 {
		return fmt.Errorf("%w: workflowId is required", ErrInvalid)
	}
	if t.SecretRef == "" || len(t.SecretRef) > 128 || strings.HasPrefix(t.SecretRef, "sk-") {
		return fmt.Errorf("%w: secretRef must reference a vault credential ID", ErrInvalid)
	}
	if t.MaxSkewSeconds <= 0 {
		t.MaxSkewSeconds = 300
	}
	if t.MaxSkewSeconds > 3600 {
		return fmt.Errorf("%w: maxSkewSeconds must be <= 3600", ErrInvalid)
	}
	return nil
}

func cloneEventTrigger(t EventTrigger) EventTrigger {
	t.SubscriptionExpiresAt = copyTime(t.SubscriptionExpiresAt)
	return t
}

func (m *MemoryStore) PutEventTrigger(ctx context.Context, t EventTrigger) (EventTrigger, error) {
	if err := validateEventTrigger(&t); err != nil {
		return EventTrigger{}, err
	}
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return EventTrigger{}, err
	}
	now := time.Now().UTC()
	if prev, ok := m.eventTriggers[t.ID]; ok {
		t.CreatedAt = prev.CreatedAt
		t.CreatedBy = prev.CreatedBy
		if t.Cursor == "" {
			t.Cursor = prev.Cursor
		}
		if t.SubscriptionID == "" {
			t.SubscriptionID = prev.SubscriptionID
		}
		if t.SubscriptionExpiresAt == nil {
			t.SubscriptionExpiresAt = copyTime(prev.SubscriptionExpiresAt)
		}
	} else {
		t.CreatedAt = now
	}
	t.UpdatedAt = now
	m.eventTriggers[t.ID] = cloneEventTrigger(t)
	return cloneEventTrigger(t), nil
}

func (m *MemoryStore) GetEventTrigger(ctx context.Context, id string) (EventTrigger, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return EventTrigger{}, err
	}
	t, ok := m.eventTriggers[strings.TrimSpace(id)]
	if !ok {
		return EventTrigger{}, ErrNotFound
	}
	return cloneEventTrigger(t), nil
}

func (m *MemoryStore) ListEventTriggers(ctx context.Context, source string) ([]EventTrigger, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	want := strings.ToLower(strings.TrimSpace(source))
	out := []EventTrigger{}
	for _, t := range m.eventTriggers {
		if want == "" || t.Source == want {
			out = append(out, cloneEventTrigger(t))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (m *MemoryStore) DeleteEventTrigger(ctx context.Context, id string) error {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	id = strings.TrimSpace(id)
	if _, ok := m.eventTriggers[id]; !ok {
		return ErrNotFound
	}
	delete(m.eventTriggers, id)
	for did, d := range m.triggerDeliveries {
		if d.TriggerID == id {
			delete(m.triggerDeliveries, did)
		}
	}
	return nil
}

func (m *MemoryStore) UpdateTriggerCursorAndSubscription(ctx context.Context, id, cursor, subID string, subExpiresAt *time.Time) error {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	t, ok := m.eventTriggers[strings.TrimSpace(id)]
	if !ok {
		return ErrNotFound
	}
	if cursor != "" {
		t.Cursor = cursor
	}
	if subID != "" {
		t.SubscriptionID = subID
	}
	if subExpiresAt != nil {
		t.SubscriptionExpiresAt = copyTime(subExpiresAt)
	}
	t.UpdatedAt = time.Now().UTC()
	m.eventTriggers[t.ID] = t
	return nil
}

func (m *MemoryStore) RecordTriggerDelivery(ctx context.Context, d TriggerDelivery) (bool, error) {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if _, ok := m.eventTriggers[d.TriggerID]; !ok {
		return false, ErrNotFound
	}
	for _, existing := range m.triggerDeliveries {
		if existing.TriggerID == d.TriggerID && existing.DeliveryID == d.DeliveryID {
			return false, nil
		}
	}
	if d.ReceivedAt.IsZero() {
		d.ReceivedAt = time.Now().UTC()
	}
	m.triggerDeliveries[d.ID] = d
	return true, nil
}

func (m *MemoryStore) UpdateTriggerDelivery(ctx context.Context, id, runID, status, errMsg string) error {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	d, ok := m.triggerDeliveries[id]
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
	m.triggerDeliveries[id] = d
	return nil
}

func (m *MemoryStore) ListTriggerDeliveries(ctx context.Context, triggerID, status string, limit int) ([]TriggerDelivery, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	wantStatus := strings.ToUpper(strings.TrimSpace(status))
	out := []TriggerDelivery{}
	for _, d := range m.triggerDeliveries {
		if (triggerID == "" || d.TriggerID == triggerID) && (wantStatus == "" || d.Status == wantStatus) {
			out = append(out, d)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].ReceivedAt.Equal(out[j].ReceivedAt) {
			return out[i].ReceivedAt.After(out[j].ReceivedAt)
		}
		return out[i].ID < out[j].ID
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func scanEventTrigger(row pgx.Row) (EventTrigger, error) {
	var t EventTrigger
	if err := row.Scan(
		&t.ID, &t.Name, &t.Source, &t.EventType, &t.WorkflowID, &t.SecretRef,
		&t.Enabled, &t.Cursor, &t.SubscriptionID, &t.SubscriptionExpiresAt,
		&t.MaxSkewSeconds, &t.CreatedBy, &t.CreatedAt, &t.UpdatedAt,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return EventTrigger{}, ErrNotFound
		}
		return EventTrigger{}, err
	}
	return t, nil
}

func (s *PostgresStore) PutEventTrigger(ctx context.Context, t EventTrigger) (_ EventTrigger, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	if err := validateEventTrigger(&t); err != nil {
		return EventTrigger{}, err
	}
	now := time.Now().UTC()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var saved EventTrigger
	err := s.writeTx(ctx, func(tx pgx.Tx) error {
		var err error
		saved, err = scanEventTrigger(tx.QueryRow(ctx, `INSERT INTO event_triggers
			(id, name, source, event_type, workflow_id, secret_ref, enabled, cursor, subscription_id, subscription_expires_at, max_skew_seconds, created_by, created_at, updated_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$13)
			ON CONFLICT (id) DO UPDATE SET
				name=EXCLUDED.name,
				source=EXCLUDED.source,
				event_type=EXCLUDED.event_type,
				workflow_id=EXCLUDED.workflow_id,
				secret_ref=EXCLUDED.secret_ref,
				enabled=EXCLUDED.enabled,
				cursor=CASE WHEN EXCLUDED.cursor='' THEN event_triggers.cursor ELSE EXCLUDED.cursor END,
				subscription_id=CASE WHEN EXCLUDED.subscription_id='' THEN event_triggers.subscription_id ELSE EXCLUDED.subscription_id END,
				subscription_expires_at=COALESCE(EXCLUDED.subscription_expires_at, event_triggers.subscription_expires_at),
				max_skew_seconds=EXCLUDED.max_skew_seconds,
				updated_at=EXCLUDED.updated_at
			RETURNING id, name, source, event_type, workflow_id, secret_ref, enabled, cursor, subscription_id, subscription_expires_at, max_skew_seconds, created_by, created_at, updated_at`,
			t.ID, t.Name, t.Source, t.EventType, t.WorkflowID, t.SecretRef, t.Enabled,
			t.Cursor, t.SubscriptionID, t.SubscriptionExpiresAt, t.MaxSkewSeconds, t.CreatedBy, now))
		return err
	})
	return saved, err
}

func (s *PostgresStore) GetEventTrigger(ctx context.Context, id string) (_ EventTrigger, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return scanEventTrigger(s.pool.QueryRow(ctx, `SELECT id, name, source, event_type, workflow_id, secret_ref, enabled, cursor, subscription_id, subscription_expires_at, max_skew_seconds, created_by, created_at, updated_at
		FROM event_triggers WHERE id=$1`, strings.TrimSpace(id)))
}

func (s *PostgresStore) ListEventTriggers(ctx context.Context, source string) (_ []EventTrigger, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rows, err := s.pool.Query(ctx, `SELECT id, name, source, event_type, workflow_id, secret_ref, enabled, cursor, subscription_id, subscription_expires_at, max_skew_seconds, created_by, created_at, updated_at
		FROM event_triggers WHERE ($1='' OR source=$1) ORDER BY id`, strings.ToLower(strings.TrimSpace(source)))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []EventTrigger{}
	for rows.Next() {
		t, err := scanEventTrigger(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *PostgresStore) DeleteEventTrigger(ctx context.Context, id string) (storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return s.writeTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM event_triggers WHERE id=$1`, strings.TrimSpace(id))
		if err == nil && tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return err
	})
}

func (s *PostgresStore) UpdateTriggerCursorAndSubscription(ctx context.Context, id, cursor, subID string, subExpiresAt *time.Time) (storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return s.writeTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE event_triggers SET
			cursor = CASE WHEN $2='' THEN cursor ELSE $2 END,
			subscription_id = CASE WHEN $3='' THEN subscription_id ELSE $3 END,
			subscription_expires_at = COALESCE($4, subscription_expires_at),
			updated_at = $5
			WHERE id=$1`, strings.TrimSpace(id), cursor, subID, subExpiresAt, time.Now().UTC())
		if err == nil && tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return err
	})
}

func (s *PostgresStore) RecordTriggerDelivery(ctx context.Context, d TriggerDelivery) (_ bool, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var fresh bool
	err := s.writeTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `INSERT INTO trigger_deliveries
			(id, trigger_id, source, delivery_id, event_type, run_id, status, error, received_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
			ON CONFLICT (trigger_id, delivery_id) DO NOTHING`,
			d.ID, d.TriggerID, d.Source, d.DeliveryID, d.EventType, d.RunID, d.Status, d.Error, time.Now().UTC())
		if err == nil {
			fresh = tag.RowsAffected() == 1
		}
		return err
	})
	return fresh, err
}

func (s *PostgresStore) UpdateTriggerDelivery(ctx context.Context, id, runID, status, errMsg string) (storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return s.writeTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE trigger_deliveries SET
			run_id = CASE WHEN $2='' THEN run_id ELSE $2 END,
			status = CASE WHEN $3='' THEN status ELSE $3 END,
			error = $4
			WHERE id=$1`, id, runID, status, errMsg)
		if err == nil && tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return err
	})
}

func (s *PostgresStore) ListTriggerDeliveries(ctx context.Context, triggerID, status string, limit int) (_ []TriggerDelivery, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rows, err := s.pool.Query(ctx, `SELECT id, trigger_id, source, delivery_id, event_type, run_id, status, error, received_at
		FROM trigger_deliveries
		WHERE ($1='' OR trigger_id=$1) AND ($2='' OR status=$2)
		ORDER BY received_at DESC, id ASC LIMIT $3`, strings.TrimSpace(triggerID), strings.ToUpper(strings.TrimSpace(status)), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TriggerDelivery{}
	for rows.Next() {
		var d TriggerDelivery
		if err := rows.Scan(&d.ID, &d.TriggerID, &d.Source, &d.DeliveryID, &d.EventType, &d.RunID, &d.Status, &d.Error, &d.ReceivedAt); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

