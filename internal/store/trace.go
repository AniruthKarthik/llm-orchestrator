package store

import (
	"context"
	"errors"
	"sort"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/jackc/pgx/v5"
)

func (m *MemoryStore) ReadTrace(ctx context.Context, runID, after string, limit int, usageOnly bool) ([]EventRecord, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if m.runs[runID] == nil {
		return nil, ErrNotFound
	}
	var cursor *EventRecord
	result := []EventRecord{}
	for _, record := range m.events {
		if record.RunID != runID {
			continue
		}
		if record.ID == after {
			cursor = &record
		}
		if !usageOnly || record.Type == "TASK_TOKEN_USAGE" {
			result = append(result, record)
		}
	}
	if after != "" && cursor == nil {
		return nil, ErrNotFound
	}
	sort.Slice(result, func(i, j int) bool { return eventBefore(result[i], result[j]) })
	if cursor != nil {
		i := sort.Search(len(result), func(i int) bool { return eventBefore(*cursor, result[i]) })
		result = result[i:]
	}
	if limit > 0 {
		result = result[:min(limit, len(result))]
	}
	for i := range result {
		result[i].Payload = core.DeepCopyMap(result[i].Payload)
	}
	return result, nil
}

func eventBefore(a, b EventRecord) bool {
	if a.Timestamp.Equal(b.Timestamp) {
		return a.ID < b.ID
	}
	return a.Timestamp.Before(b.Timestamp)
}

func (s *PostgresStore) ReadTrace(ctx context.Context, runID, after string, limit int, usageOnly bool) (_ []EventRecord, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var cursor *time.Time
	if after != "" {
		var stamp time.Time
		err := s.pool.QueryRow(ctx, "SELECT timestamp FROM event_logs WHERE run_id=$1 AND id=$2", runID, after).Scan(&stamp)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		if err != nil {
			return nil, err
		}
		cursor = &stamp
	}
	var rowLimit *int
	if limit > 0 {
		rowLimit = &limit
	}
	rows, err := s.pool.Query(ctx, `SELECT id,type,workflow_id,COALESCE(task_id,''),severity,message,payload,timestamp
		FROM event_logs WHERE run_id=$1 AND ($2::timestamptz IS NULL OR (timestamp,id)>($2,$3))
		AND (NOT $4 OR type='TASK_TOKEN_USAGE') ORDER BY timestamp,id LIMIT $5`, runID, cursor, after, usageOnly, rowLimit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []EventRecord{}
	for rows.Next() {
		event := EventRecord{RunID: runID}
		var payload []byte
		if err := rows.Scan(&event.ID, &event.Type, &event.WorkflowID, &event.TaskID, &event.Severity, &event.Message, &payload, &event.Timestamp); err != nil {
			return nil, err
		}
		if err := decodeJSONFields(jsonField{payload, &event.Payload}); err != nil {
			return nil, err
		}
		result = append(result, event)
	}
	return result, rows.Err()
}
