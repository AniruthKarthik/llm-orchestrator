package store

import (
	"context"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
)

type Metrics struct {
	Active, Completed, Failed, Pending, Total, QueueDepth int
	PendingTasks, RunningTasks, WaitingTasks              int
}

func (m *MemoryStore) ReadMetrics(ctx context.Context) (Metrics, error) {
	if err := ctx.Err(); err != nil {
		return Metrics{}, err
	}
	m.mutex.RLock()
	defer m.mutex.RUnlock()

	result := Metrics{Total: len(m.workflows)}
	for _, workflow := range m.workflows {
		switch core.WorkflowStatus(workflow.Status) {
		case core.WorkflowRunning:
			result.Active++
		case core.WorkflowCompleted:
			result.Completed++
		case core.WorkflowFailed:
			result.Failed++
		case core.WorkflowPending:
			result.Pending++
		}
	}
	for _, tasks := range m.tasks {
		for _, task := range tasks {
			switch core.TaskStatus(task.Status) {
			case core.TaskPending:
				result.PendingTasks++
			case core.TaskRunning:
				result.RunningTasks++
			case core.TaskWaitingForApproval:
				result.WaitingTasks++
			}
		}
	}
	result.QueueDepth = result.PendingTasks + result.RunningTasks
	return result, nil
}

func (s *PostgresStore) ReadMetrics(ctx context.Context) (_ Metrics, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var result Metrics
	err := s.pool.QueryRow(ctx, `
		SELECT workflows.active, workflows.completed, workflows.failed, workflows.pending, workflows.total,
		       queue.pending, queue.running, queue.waiting
		FROM (
			SELECT count(*) FILTER (WHERE status = 'RUNNING') active,
			       count(*) FILTER (WHERE status = 'COMPLETED') completed,
			       count(*) FILTER (WHERE status = 'FAILED') failed,
			       count(*) FILTER (WHERE status = 'PENDING') pending, count(*) total
			FROM workflows
		) workflows
		CROSS JOIN (
			SELECT count(*) FILTER (WHERE status = 'PENDING') pending,
			       count(*) FILTER (WHERE status = 'RUNNING') running,
			       count(*) FILTER (WHERE status = 'WAITING_FOR_APPROVAL') waiting
			FROM tasks WHERE status IN ('PENDING','RUNNING','WAITING_FOR_APPROVAL')
		) queue
	`).Scan(&result.Active, &result.Completed, &result.Failed, &result.Pending, &result.Total,
		&result.PendingTasks, &result.RunningTasks, &result.WaitingTasks)
	result.QueueDepth = result.PendingTasks + result.RunningTasks
	return result, err
}

type OverdueWorkflow struct {
	WorkflowID string
	RunID      string
}

// ListOverdueWorkflows returns active projections that have exceeded a task deadline.
func (m *MemoryStore) ListOverdueWorkflows(ctx context.Context, cutoff time.Time) ([]OverdueWorkflow, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mutex.RLock()
	defer m.mutex.RUnlock()

	var overdue []OverdueWorkflow
	for id, tasks := range m.tasks {
		for _, task := range tasks {
			if task.Status == string(core.TaskRunning) && task.StartedAt != nil && task.Timeout > 0 &&
				task.StartedAt.Add(task.Timeout).Before(cutoff) {
				overdue = append(overdue, OverdueWorkflow{WorkflowID: id, RunID: m.workflows[id].RunID})
				break
			}
		}
	}
	return overdue, nil
}

func (s *PostgresStore) ListOverdueWorkflows(ctx context.Context, cutoff time.Time) (_ []OverdueWorkflow, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rows, err := s.pool.Query(ctx, `
		SELECT DISTINCT tasks.workflow_id, COALESCE(workflows.run_id, '')
		FROM tasks JOIN workflows ON workflows.id = tasks.workflow_id
		WHERE tasks.status = 'RUNNING' AND tasks.timeout > 0
		  AND tasks.started_at < $1::timestamptz - (tasks.timeout::double precision / 1000000000) * interval '1 second'
	`, cutoff)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var overdue []OverdueWorkflow
	for rows.Next() {
		var workflow OverdueWorkflow
		if err := rows.Scan(&workflow.WorkflowID, &workflow.RunID); err != nil {
			return nil, err
		}
		overdue = append(overdue, workflow)
	}
	return overdue, rows.Err()
}
