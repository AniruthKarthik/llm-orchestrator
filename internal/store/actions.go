package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/jackc/pgx/v5"
)

const (
	EffectPending   = "PENDING"
	EffectSucceeded = "SUCCEEDED"
	EffectFailed    = "FAILED"
	EffectUncertain = "UNCERTAIN"
	EffectResolved  = "RESOLVED"

	ResolutionApplied    = "applied"
	ResolutionNotApplied = "not_applied"
)

var (
	ErrEffectUncertain  = fmt.Errorf("%w: %w and requires review", ErrConflict, core.ErrActionOutcomeUncertain)
	ErrApprovalExpired  = fmt.Errorf("%w: approval has expired", ErrConflict)
	MaxResolutionReason = 512
)

type ActionEffect struct {
	IdempotencyKey   string         `json:"idempotencyKey"`
	RunID            string         `json:"runId"`
	WorkflowID       string         `json:"workflowId"`
	TaskID           string         `json:"taskId"`
	ApprovalID       string         `json:"approvalId,omitempty"`
	Category         string         `json:"category"`
	Operation        string         `json:"operation"`
	Destination      string         `json:"destination,omitempty"`
	Scope            string         `json:"scope,omitempty"`
	ParamDigest      string         `json:"paramDigest"`
	Status           string         `json:"status"`
	ExternalRef      string         `json:"externalRef,omitempty"`
	Result           map[string]any `json:"result,omitempty"`
	Error            string         `json:"error,omitempty"`
	Attempts         int            `json:"attempts"`
	RequestedBy      string         `json:"requestedBy,omitempty"`
	ResolvedBy       string         `json:"resolvedBy,omitempty"`
	Resolution       string         `json:"resolution,omitempty"`
	ResolutionReason string         `json:"resolutionReason,omitempty"`
	CreatedAt        time.Time      `json:"createdAt"`
	UpdatedAt        time.Time      `json:"updatedAt"`
}

type ActionStore interface {
	BeginActionEffect(context.Context, ActionEffect) (ActionEffect, bool, error)
	CheckpointActionReference(ctx context.Context, effect ActionEffect, previous, reference string) error
	FinishActionEffect(ctx context.Context, key, status, externalRef string, result map[string]any, errMsg string) (ActionEffect, error)
	ResolveActionEffect(ctx context.Context, key, resolution, actor, externalRef, reason string) (ActionEffect, error)
	GetActionEffect(ctx context.Context, key string) (ActionEffect, error)
	ListActionEffects(ctx context.Context, runID, status string, limit int) ([]ActionEffect, error)
}

func cloneEffect(effect ActionEffect) ActionEffect {
	effect.Result = core.DeepCopyMap(effect.Result)
	return effect
}

func validateActionCategory(category string) bool {
	switch category {
	case "message", "file", "record", "publish", "spend":
		return true
	default:
		return false
	}
}

func validateEffectInput(effect ActionEffect) error {
	if effect.IdempotencyKey == "" || len(effect.IdempotencyKey) > 256 ||
		effect.RunID == "" || effect.WorkflowID == "" || effect.TaskID == "" ||
		!validateActionCategory(effect.Category) || effect.Operation == "" ||
		effect.ParamDigest == "" {
		return fmt.Errorf("%w: invalid action effect record", ErrInvalid)
	}
	for _, value := range []string{effect.Operation, effect.Destination, effect.Scope} {
		if len(value) > 256 || strings.IndexFunc(value, unicode.IsControl) >= 0 {
			return fmt.Errorf("%w: invalid action effect metadata", ErrInvalid)
		}
	}
	return nil
}

func validateResolutionInput(resolution, actor, externalRef, reason string) error {
	if resolution != ResolutionApplied && resolution != ResolutionNotApplied {
		return fmt.Errorf("%w: resolution must be applied or not_applied", ErrInvalid)
	}
	if strings.TrimSpace(actor) == "" || len(actor) > 256 {
		return fmt.Errorf("%w: actor identity is required", ErrInvalid)
	}
	if len(externalRef) > 256 || strings.IndexFunc(externalRef, unicode.IsControl) >= 0 {
		return fmt.Errorf("%w: invalid externalRef", ErrInvalid)
	}
	if len(reason) > MaxResolutionReason || strings.IndexFunc(reason, unicode.IsControl) >= 0 {
		return fmt.Errorf("%w: resolution reason exceeds limit or contains control characters", ErrInvalid)
	}
	return nil
}

func effectEvent(kind events.EventType, effect ActionEffect, payload map[string]any) EventRecord {
	ev := events.NewEvent(kind, effect.WorkflowID, effect.TaskID, payload)
	ev.ID = core.NewID()
	ev.RunID = effect.RunID
	ev.Timestamp = effect.UpdatedAt
	return EventToRecord(ev)
}

func (m *MemoryStore) BeginActionEffect(ctx context.Context, effect ActionEffect) (ActionEffect, bool, error) {
	if err := validateEffectInput(effect); err != nil {
		return ActionEffect{}, false, err
	}
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return ActionEffect{}, false, err
	}
	now := time.Now().UTC()
	existing, ok := m.effects[effect.IdempotencyKey]
	if !ok {
		effect.Status = EffectPending
		effect.Attempts = 1
		effect.Result = nil
		effect.Error = ""
		effect.CreatedAt = now
		effect.UpdatedAt = now
		m.effects[effect.IdempotencyKey] = cloneEffect(effect)
		return cloneEffect(effect), true, nil
	}
	if existing.WorkflowID != effect.WorkflowID || existing.ParamDigest != effect.ParamDigest {
		return cloneEffect(existing), false, fmt.Errorf("%w: idempotency key reused with different parameters", ErrConflict)
	}
	switch existing.Status {
	case EffectSucceeded:
		return cloneEffect(existing), false, nil
	case EffectResolved:
		if existing.Resolution == ResolutionApplied {
			return cloneEffect(existing), false, nil
		}
	case EffectFailed:
	case EffectPending, EffectUncertain:
		return cloneEffect(existing), false, ErrEffectUncertain
	default:
		return cloneEffect(existing), false, ErrConflict
	}
	existing.RunID = effect.RunID
	existing.ApprovalID = effect.ApprovalID
	existing.Status = EffectPending
	existing.Error = ""
	existing.Attempts++
	existing.UpdatedAt = now
	m.effects[effect.IdempotencyKey] = cloneEffect(existing)
	return cloneEffect(existing), true, nil
}

func (m *MemoryStore) CheckpointActionReference(ctx context.Context, effect ActionEffect, previous, reference string) error {
	if len(reference) == 0 || len(reference) > 256 || strings.IndexFunc(reference, unicode.IsControl) >= 0 {
		return ErrInvalid
	}
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	current, found := m.effects[effect.IdempotencyKey]
	if !found || current.ParamDigest != effect.ParamDigest || current.Attempts != effect.Attempts ||
		(current.Status != EffectPending && current.Status != EffectUncertain) ||
		(current.ExternalRef != previous && current.ExternalRef != reference) {
		return ErrConflict
	}
	current.ExternalRef = reference
	current.UpdatedAt = time.Now().UTC()
	m.effects[effect.IdempotencyKey] = current
	return nil
}

func (m *MemoryStore) FinishActionEffect(ctx context.Context, key, status, externalRef string, result map[string]any, errMsg string) (ActionEffect, error) {
	switch status {
	case EffectSucceeded, EffectFailed, EffectUncertain:
	default:
		return ActionEffect{}, fmt.Errorf("%w: invalid terminal effect status", ErrInvalid)
	}
	if status == EffectSucceeded {
		if _, err := encodeJSONField(result); err != nil {
			return ActionEffect{}, err
		}
	}
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return ActionEffect{}, err
	}
	existing, ok := m.effects[key]
	if !ok {
		return ActionEffect{}, ErrNotFound
	}
	if existing.Status != EffectPending && existing.Status != EffectUncertain {
		return ActionEffect{}, ErrConflict
	}
	existing.Status = status
	existing.ExternalRef = externalRef
	existing.Error = errMsg
	if status == EffectSucceeded {
		existing.Result = core.DeepCopyMap(result)
		existing.Error = ""
	}
	existing.UpdatedAt = time.Now().UTC()
	m.effects[key] = cloneEffect(existing)
	if status == EffectUncertain {
		m.appendEventLocked(effectEvent(events.ActionUncertain, existing, map[string]any{
			"idempotencyKey": existing.IdempotencyKey,
			"category":       existing.Category,
			"operation":      existing.Operation,
			"destination":    existing.Destination,
			"error":          existing.Error,
		}))
	}
	return cloneEffect(existing), nil
}

func (m *MemoryStore) ResolveActionEffect(ctx context.Context, key, resolution, actor, externalRef, reason string) (ActionEffect, error) {
	if err := validateResolutionInput(resolution, actor, externalRef, reason); err != nil {
		return ActionEffect{}, err
	}
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return ActionEffect{}, err
	}
	existing, ok := m.effects[key]
	if !ok {
		return ActionEffect{}, ErrNotFound
	}
	if existing.Status != EffectUncertain {
		return ActionEffect{}, fmt.Errorf("%w: only uncertain effects can be resolved", ErrConflict)
	}
	existing.Status = EffectResolved
	existing.Resolution = resolution
	existing.ResolvedBy = actor
	if externalRef != "" {
		existing.ExternalRef = externalRef
	}
	existing.ResolutionReason = reason
	existing.UpdatedAt = time.Now().UTC()
	m.effects[key] = cloneEffect(existing)
	m.appendEventLocked(effectEvent(events.ActionResolved, existing, map[string]any{
		"idempotencyKey": existing.IdempotencyKey,
		"category":       existing.Category,
		"operation":      existing.Operation,
		"resolution":     resolution,
		"resolvedBy":     actor,
		"externalRef":    existing.ExternalRef,
		"reason":         reason,
	}))
	return cloneEffect(existing), nil
}

func (m *MemoryStore) GetActionEffect(ctx context.Context, key string) (ActionEffect, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return ActionEffect{}, err
	}
	existing, ok := m.effects[key]
	if !ok {
		return ActionEffect{}, ErrNotFound
	}
	return cloneEffect(existing), nil
}

func (m *MemoryStore) ListActionEffects(ctx context.Context, runID, status string, limit int) ([]ActionEffect, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	result := []ActionEffect{}
	for _, effect := range m.effects {
		if runID != "" && effect.RunID != runID {
			continue
		}
		if status != "" && effect.Status != status {
			continue
		}
		result = append(result, cloneEffect(effect))
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].UpdatedAt.Equal(result[j].UpdatedAt) {
			return result[i].IdempotencyKey > result[j].IdempotencyKey
		}
		return result[i].UpdatedAt.After(result[j].UpdatedAt)
	})
	return result[:min(len(result), normalizeRunLimit(limit))], nil
}

const effectColumns = `idempotency_key, run_id, workflow_id, task_id, approval_id, category, operation, destination, scope, param_digest, status, external_ref, result, error, attempts, requested_by, resolved_by, resolution, resolution_reason, created_at, updated_at`

func scanEffect(row pgx.Row) (ActionEffect, error) {
	var e ActionEffect
	var rawResult []byte
	if err := row.Scan(
		&e.IdempotencyKey, &e.RunID, &e.WorkflowID, &e.TaskID, &e.ApprovalID,
		&e.Category, &e.Operation, &e.Destination, &e.Scope, &e.ParamDigest,
		&e.Status, &e.ExternalRef, &rawResult, &e.Error, &e.Attempts,
		&e.RequestedBy, &e.ResolvedBy, &e.Resolution, &e.ResolutionReason,
		&e.CreatedAt, &e.UpdatedAt,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ActionEffect{}, ErrNotFound
		}
		return ActionEffect{}, err
	}
	if len(rawResult) > 0 && string(rawResult) != "null" {
		if err := json.Unmarshal(rawResult, &e.Result); err != nil {
			return ActionEffect{}, err
		}
	}
	return e, nil
}

func (s *PostgresStore) BeginActionEffect(ctx context.Context, effect ActionEffect) (out ActionEffect, proceed bool, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	if err := validateEffectInput(effect); err != nil {
		return ActionEffect{}, false, err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	err := s.writeTx(ctx, func(tx pgx.Tx) error {
		now := time.Now().UTC()
		row, err := scanEffect(tx.QueryRow(ctx, `INSERT INTO action_effects
			(idempotency_key, run_id, workflow_id, task_id, approval_id, category, operation, destination, scope, param_digest, status, attempts, requested_by, created_at, updated_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,'PENDING',1,$11,$12,$12)
			ON CONFLICT (idempotency_key) DO NOTHING
			RETURNING `+effectColumns,
			effect.IdempotencyKey, effect.RunID, effect.WorkflowID, effect.TaskID, effect.ApprovalID,
			effect.Category, effect.Operation, effect.Destination, effect.Scope, effect.ParamDigest,
			effect.RequestedBy, now))
		if err == nil {
			out, proceed = row, true
			return nil
		}
		if !errors.Is(err, ErrNotFound) {
			return err
		}
		existing, err := scanEffect(tx.QueryRow(ctx, "SELECT "+effectColumns+" FROM action_effects WHERE idempotency_key=$1 FOR UPDATE", effect.IdempotencyKey))
		if err != nil {
			return err
		}
		if existing.WorkflowID != effect.WorkflowID || existing.ParamDigest != effect.ParamDigest {
			out = existing
			return fmt.Errorf("%w: idempotency key reused with different parameters", ErrConflict)
		}
		switch existing.Status {
		case EffectSucceeded:
			out, proceed = existing, false
			return nil
		case EffectResolved:
			if existing.Resolution == ResolutionApplied {
				out, proceed = existing, false
				return nil
			}
		case EffectFailed:
		case EffectPending, EffectUncertain:
			out = existing
			return ErrEffectUncertain
		default:
			out = existing
			return ErrConflict
		}
		updated, err := scanEffect(tx.QueryRow(ctx, `UPDATE action_effects
			SET run_id=$2, approval_id=$3, status='PENDING', error='', attempts=attempts+1, updated_at=$4
			WHERE idempotency_key=$1
			RETURNING `+effectColumns,
			effect.IdempotencyKey, effect.RunID, effect.ApprovalID, now))
		if err != nil {
			return err
		}
		out, proceed = updated, true
		return nil
	})
	return out, proceed, err
}

func (s *PostgresStore) CheckpointActionReference(ctx context.Context, effect ActionEffect, previous, reference string) (storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	if len(reference) == 0 || len(reference) > 256 || strings.IndexFunc(reference, unicode.IsControl) >= 0 {
		return ErrInvalid
	}
	return s.writeTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE action_effects SET external_ref=$5, updated_at=now()
			WHERE idempotency_key=$1 AND param_digest=$2 AND attempts=$3
			AND status IN ('PENDING','UNCERTAIN') AND external_ref IN ($4,$5)`,
			effect.IdempotencyKey, effect.ParamDigest, effect.Attempts, previous, reference)
		if err == nil && tag.RowsAffected() == 0 {
			return ErrConflict
		}
		return err
	})
}

func (s *PostgresStore) FinishActionEffect(ctx context.Context, key, status, externalRef string, result map[string]any, errMsg string) (out ActionEffect, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	switch status {
	case EffectSucceeded, EffectFailed, EffectUncertain:
	default:
		return ActionEffect{}, fmt.Errorf("%w: invalid terminal effect status", ErrInvalid)
	}
	var rawResult []byte
	if status == EffectSucceeded {
		var err error
		rawResult, err = encodeJSONField(result)
		if err != nil {
			return ActionEffect{}, err
		}
		errMsg = ""
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	err := s.writeTx(ctx, func(tx pgx.Tx) error {
		now := time.Now().UTC()
		var err error
		out, err = scanEffect(tx.QueryRow(ctx, `UPDATE action_effects
			SET status=$2, external_ref=$3, result=CASE WHEN $2='SUCCEEDED' THEN $4::jsonb ELSE result END, error=$5, updated_at=$6
			WHERE idempotency_key=$1 AND status IN ('PENDING','UNCERTAIN')
			RETURNING `+effectColumns,
			key, status, externalRef, rawResult, errMsg, now))
		if errors.Is(err, ErrNotFound) {
			var exists bool
			if checkErr := tx.QueryRow(ctx, "SELECT EXISTS (SELECT FROM action_effects WHERE idempotency_key=$1)", key).Scan(&exists); checkErr != nil {
				return checkErr
			}
			if exists {
				return ErrConflict
			}
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if status == EffectUncertain {
			return saveEvent(ctx, tx, effectEvent(events.ActionUncertain, out, map[string]any{
				"idempotencyKey": out.IdempotencyKey,
				"category":       out.Category,
				"operation":      out.Operation,
				"destination":    out.Destination,
				"error":          out.Error,
			}))
		}
		return nil
	})
	return out, err
}

func (s *PostgresStore) ResolveActionEffect(ctx context.Context, key, resolution, actor, externalRef, reason string) (out ActionEffect, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	if err := validateResolutionInput(resolution, actor, externalRef, reason); err != nil {
		return ActionEffect{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	err := s.writeTx(ctx, func(tx pgx.Tx) error {
		now := time.Now().UTC()
		var err error
		out, err = scanEffect(tx.QueryRow(ctx, `UPDATE action_effects
			SET status='RESOLVED', resolution=$2, resolved_by=$3,
			    external_ref=CASE WHEN $4<>'' THEN $4 ELSE external_ref END,
			    resolution_reason=$5, updated_at=$6
			WHERE idempotency_key=$1 AND status='UNCERTAIN'
			RETURNING `+effectColumns,
			key, resolution, actor, externalRef, reason, now))
		if errors.Is(err, ErrNotFound) {
			var exists bool
			if checkErr := tx.QueryRow(ctx, "SELECT EXISTS (SELECT FROM action_effects WHERE idempotency_key=$1)", key).Scan(&exists); checkErr != nil {
				return checkErr
			}
			if exists {
				return fmt.Errorf("%w: only uncertain effects can be resolved", ErrConflict)
			}
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		return saveEvent(ctx, tx, effectEvent(events.ActionResolved, out, map[string]any{
			"idempotencyKey": out.IdempotencyKey,
			"category":       out.Category,
			"operation":      out.Operation,
			"resolution":     resolution,
			"resolvedBy":     actor,
			"externalRef":    out.ExternalRef,
			"reason":         reason,
		}))
	})
	return out, err
}

func (s *PostgresStore) GetActionEffect(ctx context.Context, key string) (_ ActionEffect, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return scanEffect(s.pool.QueryRow(ctx, "SELECT "+effectColumns+" FROM action_effects WHERE idempotency_key=$1", key))
}

func (s *PostgresStore) ListActionEffects(ctx context.Context, runID, status string, limit int) (_ []ActionEffect, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rows, err := s.pool.Query(ctx, "SELECT "+effectColumns+` FROM action_effects
		WHERE ($1='' OR run_id=$1) AND ($2='' OR status=$2)
		ORDER BY updated_at DESC, idempotency_key DESC LIMIT $3`,
		runID, status, normalizeRunLimit(limit))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []ActionEffect{}
	for rows.Next() {
		effect, err := scanEffect(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, effect)
	}
	return result, rows.Err()
}
