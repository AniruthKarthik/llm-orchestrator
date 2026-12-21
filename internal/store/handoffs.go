package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/jackc/pgx/v5"
)

const (
	HandoffDelegated = "DELEGATED"
	HandoffCompleted = "COMPLETED"
	HandoffFailed    = "FAILED"
	HandoffCanceled  = "CANCELED"
)

type HandoffRecord struct {
	ID                   string         `json:"id"`
	ParentRunID          string         `json:"parentRunId"`
	ChildRunID           string         `json:"childRunId"`
	Depth                int            `json:"depth"`
	Capability           string         `json:"capability"`
	SelectedAgentID      string         `json:"selectedAgentId"`
	SelectedAgentVersion int            `json:"selectedAgentVersion"`
	Goal                 string         `json:"goal"`
	Reason               string         `json:"reason,omitempty"`
	Status               string         `json:"status"`
	Output               map[string]any `json:"output,omitempty"`
	Error                string         `json:"error,omitempty"`
	CreatedAt            time.Time      `json:"createdAt"`
	FinishedAt           *time.Time     `json:"finishedAt,omitempty"`
}

type HandoffStore interface {
	RecordHandoff(context.Context, HandoffRecord) error
	UpdateHandoff(ctx context.Context, id, status string, output map[string]any, errMsg string) error
	ListHandoffs(ctx context.Context, parentRunID string) ([]HandoffRecord, error)
}

func cloneHandoff(h HandoffRecord) HandoffRecord {
	h.Output = core.DeepCopyMap(h.Output)
	h.FinishedAt = copyTime(h.FinishedAt)
	return h
}

func (m *MemoryStore) RecordHandoff(ctx context.Context, h HandoffRecord) error {
	if h.ID == "" || h.ParentRunID == "" || h.ChildRunID == "" || h.Capability == "" {
		return fmt.Errorf("%w: invalid handoff record", ErrInvalid)
	}
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, exists := m.handoffs[h.ID]; exists {
		return ErrConflict
	}
	if h.CreatedAt.IsZero() {
		h.CreatedAt = time.Now().UTC()
	}
	if h.Status == "" {
		h.Status = HandoffDelegated
	}
	m.handoffs[h.ID] = cloneHandoff(h)
	return nil
}

func (m *MemoryStore) UpdateHandoff(ctx context.Context, id, status string, output map[string]any, errMsg string) error {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	h, ok := m.handoffs[id]
	if !ok {
		return ErrNotFound
	}
	now := time.Now().UTC()
	h.Status = status
	h.Output = core.DeepCopyMap(output)
	h.Error = errMsg
	h.FinishedAt = &now
	m.handoffs[id] = cloneHandoff(h)
	return nil
}

func (m *MemoryStore) ListHandoffs(ctx context.Context, parentRunID string) ([]HandoffRecord, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := []HandoffRecord{}
	for _, h := range m.handoffs {
		if parentRunID == "" || h.ParentRunID == parentRunID {
			out = append(out, cloneHandoff(h))
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].ID < out[j].ID
		}
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	return out, nil
}

func scanHandoff(row pgx.Row) (HandoffRecord, error) {
	var h HandoffRecord
	var outRaw []byte
	if err := row.Scan(
		&h.ID, &h.ParentRunID, &h.ChildRunID, &h.Depth, &h.Capability,
		&h.SelectedAgentID, &h.SelectedAgentVersion, &h.Goal, &h.Reason,
		&h.Status, &outRaw, &h.Error, &h.CreatedAt, &h.FinishedAt,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return HandoffRecord{}, ErrNotFound
		}
		return HandoffRecord{}, err
	}
	if len(outRaw) > 0 && string(outRaw) != "null" {
		if err := json.Unmarshal(outRaw, &h.Output); err != nil {
			return HandoffRecord{}, err
		}
	}
	return h, nil
}

func (s *PostgresStore) RecordHandoff(ctx context.Context, h HandoffRecord) (storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	if h.ID == "" || h.ParentRunID == "" || h.ChildRunID == "" || h.Capability == "" {
		return fmt.Errorf("%w: invalid handoff record", ErrInvalid)
	}
	if h.CreatedAt.IsZero() {
		h.CreatedAt = time.Now().UTC()
	}
	if h.Status == "" {
		h.Status = HandoffDelegated
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return s.writeTx(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO coordination_handoffs
			(id, parent_run_id, child_run_id, depth, capability, selected_agent_id, selected_agent_version, goal, reason, status, created_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
			h.ID, h.ParentRunID, h.ChildRunID, h.Depth, h.Capability,
			h.SelectedAgentID, h.SelectedAgentVersion, h.Goal, h.Reason, h.Status, h.CreatedAt)
		return err
	})
}

func (s *PostgresStore) UpdateHandoff(ctx context.Context, id, status string, output map[string]any, errMsg string) (storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	var rawOut []byte
	if output != nil {
		var err error
		rawOut, err = encodeJSONField(output)
		if err != nil {
			return err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return s.writeTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE coordination_handoffs
			SET status=$2, output=$3::jsonb, error=$4, finished_at=$5
			WHERE id=$1`, id, status, rawOut, errMsg, time.Now().UTC())
		if err == nil && tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return err
	})
}

func (s *PostgresStore) ListHandoffs(ctx context.Context, parentRunID string) (_ []HandoffRecord, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rows, err := s.pool.Query(ctx, `SELECT id, parent_run_id, child_run_id, depth, capability, selected_agent_id, selected_agent_version, goal, reason, status, output, error, created_at, finished_at
		FROM coordination_handoffs
		WHERE ($1='' OR parent_run_id=$1)
		ORDER BY created_at, id`, parentRunID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []HandoffRecord{}
	for rows.Next() {
		h, err := scanHandoff(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

