package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func (s *PostgresStore) SaveDefinition(ctx context.Context, def Definition, replace bool) (storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := def.validate(); err != nil {
		return err
	}

	return s.writeTx(ctx, func(tx pgx.Tx) error {
		return saveDefinition(ctx, tx, def, replace)
	})
}

func saveDefinition(ctx context.Context, tx pgx.Tx, def Definition, replace bool) error {
	wf := def.Workflow
	if replace {
		if err := updateWorkflow(ctx, tx, wf); err != nil {
			return err
		}
		if err := clearExecution(ctx, tx, wf.ID); err != nil {
			return err
		}
	} else {
		_, err := tx.Exec(ctx, `INSERT INTO workflows
			(id, name, description, status, created_at, timeout, failure_policy)
			VALUES ($1,$2,$3,$4,$5,$6,$7)`, wf.ID, wf.Name, wf.Description,
			wf.Status, wf.CreatedAt, int64(wf.Timeout), wf.FailurePolicy)
		if err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23505" {
				return fmt.Errorf("%w: workflow %s", ErrConflict, wf.ID)
			}
			return err
		}
	}
	for _, agent := range def.Agents {
		if err := saveAgent(ctx, tx, agent); err != nil {
			return err
		}
	}
	return replaceTasks(ctx, tx, wf.ID, def.Tasks)
}

func (s *PostgresStore) PrepareExecution(ctx context.Context, wf WorkflowRecord, tasks []TaskRecord, resume bool) (storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := (Definition{Workflow: wf, Tasks: tasks}).validate(); err != nil {
		return err
	}
	return s.writeTx(ctx, func(tx pgx.Tx) error {
		if err := saveWorkflow(ctx, tx, wf); err != nil {
			return err
		}
		if !resume {
			if err := clearExecution(ctx, tx, wf.ID); err != nil {
				return err
			}
		}
		return replaceTasks(ctx, tx, wf.ID, tasks)
	})
}

func clearExecution(ctx context.Context, tx pgx.Tx, workflowID string) error {
	if _, err := tx.Exec(ctx, "DELETE FROM artifacts WHERE workflow_id = $1", workflowID); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, "DELETE FROM checkpoints WHERE workflow_id = $1", workflowID)
	return err
}

func replaceTasks(ctx context.Context, tx pgx.Tx, workflowID string, tasks []TaskRecord) error {
	ids := make([]string, 0, len(tasks))
	for _, task := range tasks {
		if err := saveTask(ctx, tx, task); err != nil {
			return err
		}
		ids = append(ids, task.ID)
	}
	_, err := tx.Exec(ctx, "DELETE FROM tasks WHERE workflow_id = $1 AND id <> ALL($2)", workflowID, ids)
	return err
}

func (s *PostgresStore) CompleteTask(ctx context.Context, task TaskRecord, artifact ArtifactRecord) (storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if task.ID != artifact.TaskID || task.WorkflowID != artifact.WorkflowID {
		return fmt.Errorf("%w: artifact owner does not match task", ErrInvalid)
	}
	if _, err := encodeJSONFields(task); err != nil {
		return err
	}
	if _, err := encodeJSONFields(artifact); err != nil {
		return err
	}
	if task.RunID != "" {
		if artifact.RunID != task.RunID {
			return ErrConflict
		}
		return s.writeTx(ctx, func(tx pgx.Tx) error {
			projected, err := lockActiveRunTask(ctx, tx, task)
			if err != nil {
				return err
			}
			if err := persistRunTask(ctx, tx, task, projected); err != nil {
				return err
			}
			if err := insertRunArtifact(ctx, tx, artifact); err != nil {
				return err
			}
			if projected {
				return saveArtifact(ctx, tx, artifact)
			}
			return nil
		})
	}
	return s.writeTx(ctx, func(tx pgx.Tx) error {
		if err := updateTask(ctx, tx, task); err != nil {
			return err
		}
		return saveArtifact(ctx, tx, artifact)
	})
}

func (s *PostgresStore) UpdateTask(ctx context.Context, record TaskRecord) (storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if record.RunID == "" {
		return updateTask(ctx, s.pool, record)
	}
	return s.writeTx(ctx, func(tx pgx.Tx) error {
		projected, err := lockActiveRunTask(ctx, tx, record)
		if err != nil {
			return err
		}
		return persistRunTask(ctx, tx, record, projected)
	})
}
