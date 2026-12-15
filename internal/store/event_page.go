package store

import (
	"context"
	"slices"
	"sort"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/jackc/pgx/v5"
)

// EventPage uses commit-ordered sequences. Cursor is the current feed position
// even when the requested page contains no events.
type EventPage struct {
	Events []EventRecord `json:"events"`
	Cursor int64         `json:"cursor"`
	More   bool          `json:"more"`
	Reset  bool          `json:"reset,omitempty"`
}

func (m *MemoryStore) ReadEventPage(ctx context.Context, workflowID string, after *int64, limit int) (EventPage, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return EventPage{}, err
	}
	limit = normalizeRunLimit(limit)
	page := EventPage{Events: make([]EventRecord, 0, limit+1), Cursor: m.eventSequence}
	if after != nil && *after > page.Cursor {
		page.Reset, after = true, nil
	}
	add := func(event EventRecord) {
		if workflowID == "" || event.WorkflowID == workflowID {
			event.Payload = core.DeepCopyMap(event.Payload)
			page.Events = append(page.Events, event)
		}
	}
	if after == nil {
		for i := len(m.events) - 1; i >= 0 && len(page.Events) < limit; i-- {
			add(m.events[i])
		}
		slices.Reverse(page.Events)
		return page, nil
	}
	start := sort.Search(len(m.events), func(i int) bool { return m.events[i].Sequence > *after })
	for i := start; i < len(m.events) && len(page.Events) <= limit; i++ {
		add(m.events[i])
	}
	page.finish(limit)
	return page, nil
}

func (p *EventPage) finish(limit int) {
	if len(p.Events) > limit {
		p.More = true
		p.Events = p.Events[:limit]
		p.Cursor = p.Events[limit-1].Sequence
	}
}

func (s *PostgresStore) ReadEventPage(ctx context.Context, workflowID string, after *int64, limit int) (page EventPage, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	limit = normalizeRunLimit(limit)
	storeErr = pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, "SELECT COALESCE(max(sequence), 0) FROM event_logs").Scan(&page.Cursor); err != nil {
			return err
		}
		if after != nil && *after > page.Cursor {
			page.Reset, after = true, nil
		}
		query := `
			SELECT id,type,workflow_id,COALESCE(task_id,''),severity,message,payload,timestamp,COALESCE(run_id,''),sequence
			FROM event_logs WHERE ($1 = '' OR workflow_id = $1)`
		var rows pgx.Rows
		var err error
		if after == nil {
			rows, err = tx.Query(ctx, query+" ORDER BY sequence DESC LIMIT $2", workflowID, limit)
		} else {
			rows, err = tx.Query(ctx, query+" AND sequence > $3 ORDER BY sequence LIMIT $2", workflowID, limit+1, *after)
		}
		if err != nil {
			return err
		}
		page.Events, err = scanEventRows(rows, true)
		if after == nil {
			slices.Reverse(page.Events)
		}
		page.finish(limit)
		return err
	})
	return page, storeErr
}

func scanEventRows(rows pgx.Rows, sequence bool) ([]EventRecord, error) {
	defer rows.Close()
	records := []EventRecord{}
	for rows.Next() {
		var event EventRecord
		var payload []byte
		values := []any{&event.ID, &event.Type, &event.WorkflowID, &event.TaskID, &event.Severity, &event.Message,
			&payload, &event.Timestamp, &event.RunID}
		if sequence {
			values = append(values, &event.Sequence)
		}
		if err := rows.Scan(values...); err != nil {
			return nil, err
		}
		if err := decodeJSONFields(jsonField{payload, &event.Payload}); err != nil {
			return nil, err
		}
		records = append(records, event)
	}
	return records, rows.Err()
}
