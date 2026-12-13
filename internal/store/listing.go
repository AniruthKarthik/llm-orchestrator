package store

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"
)

type QueueEntry struct {
	ID         string    `json:"id"`
	WorkflowID string    `json:"workflowId"`
	Name       string    `json:"name"`
	Status     string    `json:"status"`
	CreatedAt  time.Time `json:"createdAt"`
}

type QueueCursor struct {
	Status     string
	WorkflowID string
	ID         string
}

func (entry QueueEntry) Cursor() QueueCursor {
	return QueueCursor{Status: entry.Status, WorkflowID: entry.WorkflowID, ID: entry.ID}
}

func compareQueue(a, b QueueCursor) int {
	return cmp.Or(cmp.Compare(a.Status, b.Status), cmp.Compare(a.WorkflowID, b.WorkflowID), cmp.Compare(a.ID, b.ID))
}

func matchesSearch(search string, fields ...string) bool {
	if search == "" {
		return true
	}
	for _, field := range fields {
		if strings.Contains(strings.ToLower(field), search) {
			return true
		}
	}
	return false
}

func (m *MemoryStore) ListWorkflowPage(ctx context.Context, after, search string, limit int) ([]WorkflowRecord, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(m.workflows))
	search = strings.ToLower(search)
	for id, record := range m.workflows {
		if id > after && matchesSearch(search, record.Name, record.Description) {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	ids = ids[:min(len(ids), limit)]
	result := make([]WorkflowRecord, 0, len(ids))
	for _, id := range ids {
		workflow := copyWorkflow(m.workflows[id])
		workflow.TaskCount = len(m.tasks[id])
		result = append(result, workflow)
	}
	return result, nil
}

func (m *MemoryStore) ListQueuePage(ctx context.Context, after QueueCursor, search string, limit int) ([]QueueEntry, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	result := []QueueEntry{}
	search = strings.ToLower(search)
	for _, tasks := range m.tasks {
		for _, task := range tasks {
			switch task.Status {
			case "PENDING", "RUNNING", "WAITING_FOR_APPROVAL":
				entry := QueueEntry{ID: task.ID, WorkflowID: task.WorkflowID, Name: task.Name, Status: task.Status, CreatedAt: task.CreatedAt}
				if compareQueue(entry.Cursor(), after) > 0 && matchesSearch(search, entry.ID, entry.WorkflowID, entry.Name) {
					result = append(result, entry)
				}
			}
		}
	}
	slices.SortFunc(result, func(a, b QueueEntry) int { return compareQueue(a.Cursor(), b.Cursor()) })
	return result[:min(len(result), limit)], nil
}

const workflowPageQuery = `
		SELECT w.id, w.name, COALESCE(w.description,''), w.status, w.created_at, w.started_at,
		       w.finished_at, w.timeout, w.failure_policy, COALESCE(w.run_id,''),
		       (SELECT count(*) FROM tasks WHERE workflow_id = w.id)
		FROM workflows w WHERE w.id COLLATE "C" > $1
		AND ($3 = '' OR strpos(lower(w.name), lower($3)) > 0 OR strpos(lower(w.description), lower($3)) > 0)
		ORDER BY w.id COLLATE "C" LIMIT $2`

func (s *PostgresStore) ListWorkflowPage(ctx context.Context, after, search string, limit int) (_ []WorkflowRecord, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	// Limit workflows before counting their tasks. The tasks primary key starts
	// with id, and the workflow_id index supports each page's count lookup.
	rows, err := s.pool.Query(ctx, workflowPageQuery, after, limit, search)
	if err != nil {
		return nil, err
	}
	return scanWorkflowRows(rows)
}

const queuePageQuery = `
		SELECT id, workflow_id, name, status, created_at FROM tasks
		WHERE status IN ('PENDING', 'RUNNING', 'WAITING_FOR_APPROVAL')
		  AND (status COLLATE "C", workflow_id COLLATE "C", id COLLATE "C") > ($1, $2, $3)
		AND ($5 = '' OR strpos(lower(id), lower($5)) > 0 OR strpos(lower(workflow_id), lower($5)) > 0 OR strpos(lower(name), lower($5)) > 0)
		ORDER BY status COLLATE "C", workflow_id COLLATE "C", id COLLATE "C" LIMIT $4`

func (s *PostgresStore) ListQueuePage(ctx context.Context, after QueueCursor, search string, limit int) (_ []QueueEntry, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rows, err := s.pool.Query(ctx, queuePageQuery,
		after.Status, after.WorkflowID, after.ID, limit, search)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []QueueEntry{}
	for rows.Next() {
		var entry QueueEntry
		if err := rows.Scan(&entry.ID, &entry.WorkflowID, &entry.Name, &entry.Status, &entry.CreatedAt); err != nil {
			return nil, err
		}
		result = append(result, entry)
	}
	return result, rows.Err()
}
