package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/jackc/pgx/v5"
)

func (s *PostgresStore) CreateRun(ctx context.Context, run RunRecord, tasks []TaskRecord, artifacts []ArtifactRecord) (storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	if err := validateNewRun(run, tasks, artifacts); err != nil {
		return err
	}
	definition, err := encodeJSONField(run.Definition)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	write := s.writeTx
	if run.Admission.ChannelGoal != nil {
		write = s.writeBudgetTx
	}
	return write(ctx, func(tx pgx.Tx) error {
		if admission := run.Admission.ChannelGoal; admission != nil {
			if err := admitPostgresChannelGoal(ctx, tx, *admission, run.Definition.RequestedBy); err != nil {
				return err
			}
		}
		tag, err := tx.Exec(ctx, `INSERT INTO execution_runs
			(id, workflow_id, parent_id, status, definition, projected, created_at)
			VALUES ($1,$2,NULLIF($3,''),$4,$5,$6,$7) ON CONFLICT (id) DO NOTHING`,
			run.ID, run.WorkflowID, run.ParentID, run.Status, definition, run.Projected, run.CreatedAt)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrConflict
		}
		for _, task := range tasks {
			if err := saveRunTask(ctx, tx, task); err != nil {
				return err
			}
		}
		for _, artifact := range artifacts {
			if err := insertRunArtifact(ctx, tx, artifact); err != nil {
				return err
			}
		}
		if admission := run.Admission.Trigger; admission != nil {
			return admitPostgresTriggerRun(ctx, tx, run, *admission)
		}
		if admission := run.Admission.Schedule; admission != nil {
			return admitPostgresScheduleRun(ctx, tx, run, *admission)
		}
		if admission := run.Admission.App; admission != nil {
			return admitPostgresAppRun(ctx, tx, run, *admission)
		}
		if admission := run.Admission.Voice; admission != nil {
			_, err := commitPostgresVoiceTransition(ctx, tx, *admission, run.ID, run.Definition.RequestedBy)
			return err
		}
		return nil
	})
}

func saveRunTask(ctx context.Context, tx pgx.Tx, task TaskRecord) error {
	raw, err := encodeJSONField(task)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO execution_tasks (run_id, task_id, state)
		VALUES ($1,$2,$3) ON CONFLICT (run_id, task_id) DO UPDATE SET state = EXCLUDED.state`,
		task.RunID, task.ID, raw)
	return err
}

func insertRunArtifact(ctx context.Context, tx pgx.Tx, artifact ArtifactRecord) error {
	raw, err := encodeJSONField(artifact)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, "INSERT INTO execution_artifacts (run_id, task_id, id, data) VALUES ($1,$2,$3,$4)",
		artifact.RunID, artifact.TaskID, artifact.ID, raw)
	return err
}

const runSummaryColumns = `id, workflow_id, COALESCE(parent_id,''), status, error, created_at, started_at, finished_at, projected`

func scanRun(row pgx.Row, withDefinition bool) (RunRecord, error) {
	var run RunRecord
	var raw []byte
	fields := []any{&run.ID, &run.WorkflowID, &run.ParentID, &run.Status, &run.Error, &run.CreatedAt, &run.StartedAt, &run.FinishedAt, &run.Projected}
	if withDefinition {
		fields = append(fields, &raw)
	}
	if err := row.Scan(fields...); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return run, ErrNotFound
		}
		return run, err
	}
	if withDefinition {
		return run, decodeJSONFields(jsonField{raw, &run.Definition})
	}
	return run, nil
}

func (s *PostgresStore) GetRun(ctx context.Context, id string) (_ RunDetail, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var detail RunDetail
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		run, err := scanRun(tx.QueryRow(ctx, "SELECT "+runSummaryColumns+", definition FROM execution_runs WHERE id=$1", id), true)
		if err != nil {
			return err
		}
		detail.RunRecord = run
		detail.Tasks, err = listRunJSON[TaskRecord](ctx, tx, "SELECT state FROM execution_tasks WHERE run_id=$1 ORDER BY task_id", id)
		if err != nil {
			return err
		}
		detail.Attempts, err = listRunJSON[TaskRecord](ctx, tx, "SELECT state FROM execution_attempts WHERE run_id=$1 ORDER BY task_id, attempt", id)
		if err != nil {
			return err
		}
		detail.Artifacts, err = listRunJSON[ArtifactRecord](ctx, tx, "SELECT data FROM execution_artifacts WHERE run_id=$1 ORDER BY id", id)
		if err != nil {
			return err
		}
		detail.Approvals, err = listRunJSON[ApprovalRecord](ctx, tx, "SELECT state FROM execution_approvals WHERE run_id=$1 ORDER BY id", id)
		return err
	})
	return detail, err
}

func listRunJSON[T any](ctx context.Context, tx pgx.Tx, query, id string) ([]T, error) {
	rows, err := tx.Query(ctx, query, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []T{}
	for rows.Next() {
		var raw []byte
		var value T
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		if err := decodeJSONFields(jsonField{raw, &value}); err != nil {
			return nil, err
		}
		out = append(out, value)
	}
	return out, rows.Err()
}

func (s *PostgresStore) ListRuns(ctx context.Context, workflowID, before string, limit int) (_ []RunRecord, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var cursor *time.Time
	if before != "" {
		var createdAt time.Time
		err := s.pool.QueryRow(ctx, "SELECT created_at FROM execution_runs WHERE id=$1 AND ($2='' OR workflow_id=$2)", before, workflowID).Scan(&createdAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		if err != nil {
			return nil, err
		}
		cursor = &createdAt
	}
	rows, err := s.pool.Query(ctx, "SELECT "+runSummaryColumns+` FROM execution_runs
		WHERE ($1='' OR workflow_id=$1) AND ($2::timestamptz IS NULL OR (created_at,id)<($2,$3))
		ORDER BY created_at DESC,id DESC LIMIT $4`, workflowID, cursor, before, normalizeRunLimit(limit))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RunRecord{}
	for rows.Next() {
		run, err := scanRun(rows, false)
		if err != nil {
			return nil, err
		}
		out = append(out, run)
	}
	return out, rows.Err()
}

func (s *PostgresStore) StartRun(ctx context.Context, workflow WorkflowRecord, tasks []TaskRecord) (storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return s.writeBudgetTx(ctx, func(tx pgx.Tx) error {
		policy, err := lockBudgetPolicy(ctx, tx)
		if err != nil {
			return err
		}
		var projected bool
		err = tx.QueryRow(ctx, `UPDATE execution_runs SET status=$3, started_at=$4
			WHERE id=$1 AND workflow_id=$2 AND status='QUEUED' RETURNING projected`,
			workflow.RunID, workflow.ID, RunRunning, workflow.StartedAt).Scan(&projected)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrConflict
		}
		if err != nil {
			return err
		}
		if err := checkPostgresRunQuota(ctx, tx, policy.MaxConcurrentRuns, workflow.RunID); err != nil {
			return err
		}
		if err := saveEvent(ctx, tx, EventToRecord(RunTransition(workflow, RunRunning, ""))); err != nil {
			return err
		}
		if !projected {
			return nil
		}
		if err := saveWorkflow(ctx, tx, workflow); err != nil {
			return err
		}
		if err := clearExecution(ctx, tx, workflow.ID); err != nil {
			return err
		}
		if err := replaceTasks(ctx, tx, workflow.ID, tasks); err != nil {
			return err
		}
		artifacts, err := listRunJSON[ArtifactRecord](ctx, tx, "SELECT data FROM execution_artifacts WHERE run_id=$1", workflow.RunID)
		if err != nil {
			return err
		}
		for _, artifact := range artifacts {
			if err := saveArtifact(ctx, tx, artifact); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *PostgresStore) FinishRun(ctx context.Context, workflow WorkflowRecord, status, message string) (storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return s.writeTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE execution_runs SET status=$3, error=$4, finished_at=$5
			WHERE id=$1 AND workflow_id=$2 AND status IN ('QUEUED','RUNNING')`,
			workflow.RunID, workflow.ID, status, message, workflow.FinishedAt)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrConflict
		}
		if status != RunCompleted {
			if err := terminateRunWork(ctx, tx, workflow.RunID, message, workflow.FinishedAt); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, "UPDATE workflows SET status=$3, finished_at=$4 WHERE id=$1 AND run_id=$2",
			workflow.ID, workflow.RunID, workflow.Status, workflow.FinishedAt); err != nil {
			return err
		}
		return saveEvent(ctx, tx, EventToRecord(RunTransition(workflow, status, message)))
	})
}

func (s *PostgresStore) InterruptRuns(ctx context.Context) (_ int, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	now := time.Now()
	var count int
	err := s.writeTx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `UPDATE execution_runs SET status='INTERRUPTED',error=$1,finished_at=$2
			WHERE status='RUNNING' RETURNING id,workflow_id`, interruptionMessage, now)
		if err != nil {
			return err
		}
		var runs []RunRecord
		for rows.Next() {
			var run RunRecord
			if err := rows.Scan(&run.ID, &run.WorkflowID); err != nil {
				rows.Close()
				return err
			}
			runs = append(runs, run)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, run := range runs {
			if err := interruptPostgresRun(ctx, tx, run, now); err != nil {
				return err
			}
		}
		count = len(runs)
		return nil
	})
	return count, err
}

func interruptPostgresRun(ctx context.Context, tx pgx.Tx, run RunRecord, now time.Time) error {
	if err := terminateRunWork(ctx, tx, run.ID, interruptionMessage, &now); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, "UPDATE workflows SET status='FAILED', finished_at=$2 WHERE run_id=$1", run.ID, now); err != nil {
		return err
	}
	return saveEvent(ctx, tx, interruptionEvent(run, now))
}

func terminateRunWork(ctx context.Context, tx pgx.Tx, runID, message string, now *time.Time) error {
	patch, err := encodeJSONField(map[string]any{"status": string(core.TaskCanceled), "error": message, "finishedAt": now})
	if err != nil {
		return err
	}
	for _, query := range []string{
		`UPDATE execution_tasks SET state=state || $2::jsonb WHERE run_id=$1 AND state->>'status' NOT IN ('COMPLETED','FAILED','CANCELED','SKIPPED')`,
		`UPDATE execution_attempts SET state=state || $2::jsonb WHERE run_id=$1 AND state->>'status' NOT IN ('COMPLETED','FAILED','CANCELED','SKIPPED')`,
	} {
		if _, err := tx.Exec(ctx, query, runID, patch); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE execution_approvals SET state=state || jsonb_build_object('status','EXPIRED','decidedAt',$2::timestamptz)
		WHERE run_id=$1 AND state->>'status'='PENDING'`, runID, now); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE action_effects SET status='UNCERTAIN', error=$2, updated_at=$3
		WHERE run_id=$1 AND status='PENDING'`, runID, message, now); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE usage_reservations SET status='RELEASED', updated_at=$2
		WHERE run_id=$1 AND status='RESERVED' AND NOT retain_on_failure`, runID, now); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE worker_assignments SET status='CANCELED', lease_epoch=lease_epoch+1, error=$2, finished_at=$3
		WHERE run_id=$1 AND status IN ('QUEUED','CLAIMED')`, runID, message, now); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE tasks SET status='CANCELED',error=$2,finished_at=$3
		WHERE EXISTS (SELECT FROM workflows w WHERE w.id=tasks.workflow_id AND w.run_id=$1)
		AND tasks.status NOT IN ('COMPLETED','FAILED','CANCELED','SKIPPED')`, runID, message, now)
	return err
}

func lockActiveRunTask(ctx context.Context, tx pgx.Tx, task TaskRecord) (bool, error) {
	var projected bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM workflows WHERE id=r.workflow_id AND run_id=r.id)
		FROM execution_runs r JOIN execution_tasks t ON t.run_id=r.id
		WHERE r.id=$1 AND r.workflow_id=$2 AND t.task_id=$3 AND r.status='RUNNING'
		FOR SHARE OF r`, task.RunID, task.WorkflowID, task.ID).Scan(&projected)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ErrConflict
	}
	return projected, err
}

func persistRunTask(ctx context.Context, tx pgx.Tx, task TaskRecord, projected bool) error {
	if err := saveRunTask(ctx, tx, task); err != nil {
		return err
	}
	if task.Attempt > 0 {
		if err := saveAttempt(ctx, tx, task); err != nil {
			return err
		}
	}
	if event, ok := TaskTransition(task); ok {
		if err := saveEvent(ctx, tx, EventToRecord(event)); err != nil {
			return err
		}
	}
	if projected {
		return updateTask(ctx, tx, task)
	}
	return nil
}

func saveAttempt(ctx context.Context, tx pgx.Tx, task TaskRecord) error {
	raw, err := encodeJSONField(task)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO execution_attempts (run_id,task_id,attempt,state) VALUES ($1,$2,$3,$4)
		ON CONFLICT (run_id,task_id,attempt) DO UPDATE SET state=EXCLUDED.state
		WHERE execution_attempts.state->>'status' NOT IN ('COMPLETED','FAILED','CANCELED','SKIPPED')`,
		task.RunID, task.ID, task.Attempt, raw)
	return err
}

func (s *PostgresStore) SaveAttempt(ctx context.Context, task TaskRecord) (storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return s.writeTx(ctx, func(tx pgx.Tx) error {
		if _, err := lockActiveRunTask(ctx, tx, task); err != nil {
			return err
		}
		return saveAttempt(ctx, tx, task)
	})
}

func (s *PostgresStore) SaveApproval(ctx context.Context, approval ApprovalRecord, task TaskRecord) (storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	if err := validateApprovalOwner(approval, task); err != nil {
		return err
	}
	raw, err := encodeJSONField(approval)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return s.writeTx(ctx, func(tx pgx.Tx) error {
		projected, err := lockActiveRunTask(ctx, tx, task)
		if err != nil {
			return err
		}
		if err := persistRunTask(ctx, tx, task, projected); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "INSERT INTO execution_approvals (id,run_id,task_id,state) VALUES ($1,$2,$3,$4)",
			approval.ID, approval.RunID, approval.TaskID, raw)
		if err != nil {
			return err
		}
		return saveEvent(ctx, tx, EventToRecord(ApprovalTransition(approval)))
	})
}

func (s *PostgresStore) DecideRunApproval(ctx context.Context, approval ApprovalRecord) (storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	if !validApprovalDecision(approval.Status) {
		return fmt.Errorf("%w: invalid approval status", ErrInvalid)
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return s.writeTx(ctx, func(tx pgx.Tx) error {
		var raw []byte
		err := tx.QueryRow(ctx, `UPDATE execution_approvals
			SET state=state || jsonb_strip_nulls(jsonb_build_object(
				'status', $4::text,
				'decidedAt', $5::timestamptz,
				'decidedBy', NULLIF($6::text, ''),
				'reason', NULLIF($7::text, '')
			))
			WHERE id=$1 AND run_id=$2 AND task_id=$3
			AND (state->>'status'='PENDING' OR ($4::text='INVALIDATED' AND state->>'status'='APPROVED'))
			AND ($4::text<>'APPROVED' OR state->>'expiresAt' IS NULL OR (state->>'expiresAt')::timestamptz > now())
			AND EXISTS (SELECT FROM execution_runs WHERE id=$2 AND status='RUNNING')
			RETURNING state`,
			approval.ID, approval.RunID, approval.TaskID, approval.Status, approval.DecidedAt, approval.DecidedBy, approval.Reason).Scan(&raw)
		if errors.Is(err, pgx.ErrNoRows) {
			if approval.Status == ApprovalApproved {
				var existingRaw []byte
				if scanErr := tx.QueryRow(ctx, `SELECT state FROM execution_approvals
					WHERE id=$1 AND run_id=$2 AND task_id=$3 AND state->>'status'='PENDING'
					AND state->>'expiresAt' IS NOT NULL AND (state->>'expiresAt')::timestamptz <= now()`,
					approval.ID, approval.RunID, approval.TaskID).Scan(&existingRaw); scanErr == nil {
					return ErrApprovalExpired
				}
			}
			return ErrConflict
		}
		if err != nil {
			return err
		}
		if approval.Status != ApprovalExpired {
			var updated ApprovalRecord
			if err := decodeJSONFields(jsonField{raw, &updated}); err != nil {
				return err
			}
			return saveEvent(ctx, tx, EventToRecord(ApprovalDecisionEvent(updated)))
		}
		return nil
	})
}

func (s *PostgresStore) ListApprovals(ctx context.Context, status string, limit int) (_ []ApprovalRecord, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rows, err := s.pool.Query(ctx, `SELECT state FROM execution_approvals
		WHERE ($1='' OR $1='ALL' OR state->>'status'=$1)
		ORDER BY (state->>'createdAt')::timestamptz DESC, id DESC LIMIT $2`,
		status, normalizeRunLimit(limit))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []ApprovalRecord{}
	for rows.Next() {
		var raw []byte
		var record ApprovalRecord
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		if err := decodeJSONFields(jsonField{raw, &record}); err != nil {
			return nil, err
		}
		result = append(result, record)
	}
	return result, rows.Err()
}

func (s *PostgresStore) ListRunEvents(ctx context.Context, id string, limit int) (_ []EventRecord, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var exists bool
	if err := s.pool.QueryRow(ctx, "SELECT EXISTS (SELECT FROM execution_runs WHERE id=$1)", id).Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		return nil, fmt.Errorf("%w: execution %s", ErrNotFound, id)
	}
	return s.listEvents(ctx, "", id, normalizeRunLimit(limit))
}

func (s *PostgresStore) GetRunCheckpoint(ctx context.Context, id string) (_ CheckpointRecord, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	record := CheckpointRecord{RunID: id}
	err := s.pool.QueryRow(ctx, `SELECT r.workflow_id,c.state_data,c.created_at FROM execution_checkpoints c
		JOIN execution_runs r ON r.id=c.run_id WHERE c.run_id=$1 ORDER BY c.id DESC LIMIT 1`, id).
		Scan(&record.WorkflowID, &record.StateData, &record.Timestamp)
	if errors.Is(err, pgx.ErrNoRows) {
		return CheckpointRecord{}, ErrNotFound
	}
	return record, err
}

func (s *PostgresStore) ListLegacyArtifacts(ctx context.Context, workflowID string) (_ []ArtifactRecord, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var artifacts []ArtifactRecord
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var err error
		artifacts, err = listRunJSON[ArtifactRecord](ctx, tx, `SELECT data FROM legacy_execution_artifacts
			WHERE ($1='' OR workflow_id=$1) ORDER BY id`, workflowID)
		return err
	})
	return artifacts, err
}

// AcquireExecutionOwner excludes another local executor using the same database schema.
func (s *PostgresStore) AcquireExecutionOwner(ctx context.Context) (_ func(), storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	conn, err := pgx.ConnectConfig(ctx, s.pool.Config().ConnConfig)
	if err != nil {
		return nil, err
	}
	release := func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = conn.Close(closeCtx)
	}
	var acquired bool
	err = conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(
		hashtext(current_database()), hashtext(current_schema() || '/llm-orchestrator-executor'))`).Scan(&acquired)
	if err != nil || !acquired {
		release()
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("%w: another executor already owns this PostgreSQL schema", ErrConflict)
	}
	var epoch int64
	if err := conn.QueryRow(ctx, "UPDATE workspace_binding SET owner_epoch=owner_epoch+1 RETURNING owner_epoch").Scan(&epoch); err != nil {
		release()
		return nil, err
	}
	s.ownerEpoch.Store(epoch)
	return release, nil
}

func (s *PostgresStore) GetRunSummary(ctx context.Context, id string) (_ RunRecord, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return scanRun(s.pool.QueryRow(ctx, "SELECT "+runSummaryColumns+" FROM execution_runs WHERE id=$1", id), false)
}

func (s *PostgresStore) QueuedRuns(ctx context.Context) ([]RunRecord, error) {
	rows, err := s.pool.Query(ctx, "SELECT "+runSummaryColumns+" FROM execution_runs WHERE status='QUEUED' ORDER BY created_at,id LIMIT 65")
	if err != nil {
		return nil, classifyPostgresError(err)
	}
	defer rows.Close()
	result := []RunRecord{}
	for rows.Next() {
		run, err := scanRun(rows, false)
		if err != nil {
			return nil, classifyPostgresError(err)
		}
		result = append(result, run)
	}
	return result, classifyPostgresError(rows.Err())
}
