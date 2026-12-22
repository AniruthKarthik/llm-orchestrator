package store

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/golang-migrate/migrate/v4"
	_ "github.com/golang-migrate/migrate/v4/database/postgres"
	_ "github.com/golang-migrate/migrate/v4/source/file"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

type postgresWriter interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

type PostgresStore struct {
	ownerEpoch atomic.Int64
	workspace  string
	pool       *pgxpool.Pool
}

func NewPostgresStore(ctx context.Context, connString string, migrationsPath string) (*PostgresStore, error) {
	return OpenWorkspace(ctx, connString, migrationsPath, DefaultWorkspace)
}

func openPostgres(ctx context.Context, connString string, migrationsPath string) (*PostgresStore, error) {
	// Pin every pooled connection and the migration driver to the same single schema.
	conn, err := pgx.Connect(ctx, connString)
	if err != nil {
		return nil, fmt.Errorf("connect to workspace database: %w", err)
	}
	var schema string
	err = conn.QueryRow(ctx, "SELECT current_schema()").Scan(&schema)
	_ = conn.Close(ctx)
	if err != nil {
		return nil, fmt.Errorf("resolve workspace schema: %w", err)
	}
	target, err := url.Parse(connString)
	if err != nil {
		return nil, err
	}
	params := target.Query()
	params.Set("search_path", pgx.Identifier{schema}.Sanitize())
	target.RawQuery = params.Encode()
	connString = target.String()

	// Run migrations
	if migrationsPath != "" {
		if err := migratePostgres(ctx, connString, migrationsPath); err != nil {
			return nil, err
		}
	}

	// Create connection pool
	config, err := pgxpool.ParseConfig(connString)
	if err != nil {
		return nil, fmt.Errorf("could not parse connection string: %w", err)
	}

	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("could not create connection pool: %w", err)
	}

	// Ping to verify connection
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("could not ping database: %w", err)
	}

	return &PostgresStore{
		pool: pool,
	}, nil
}

func migratePostgres(ctx context.Context, connString, path string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	target, err := url.Parse(connString)
	if err != nil {
		return fmt.Errorf("parse migration database URL: %w", err)
	}
	timeout := 15 * time.Second
	if deadline, ok := ctx.Deadline(); ok {
		timeout = min(timeout, time.Until(deadline))
	}
	params := target.Query()
	// The migration driver has its own connection and statement timeouts.
	// Respect explicit connection settings and bound the defaults.
	defaults := map[string]string{
		"connect_timeout":     strconv.Itoa(max(1, int(min(timeout, 5*time.Second)/time.Second))),
		"lock_timeout":        strconv.FormatInt(max(1, min(timeout, 5*time.Second).Milliseconds()), 10),
		"x-statement-timeout": strconv.FormatInt(max(1, timeout.Milliseconds()), 10),
	}
	for name, value := range defaults {
		if !params.Has(name) {
			params.Set(name, value)
		}
	}
	target.RawQuery = params.Encode()
	m, err := migrate.New(fmt.Sprintf("file://%s", path), target.String())
	if err != nil {
		return fmt.Errorf("could not create migrate instance: %w", err)
	}
	stop := context.AfterFunc(ctx, func() {
		select {
		case m.GracefulStop <- true:
		default:
		}
	})
	runErr := m.Up()
	stop()
	sourceErr, databaseErr := m.Close()
	if errors.Is(runErr, migrate.ErrNoChange) {
		runErr = nil
	}
	if err := errors.Join(runErr, sourceErr, databaseErr, ctx.Err()); err != nil {
		return fmt.Errorf("could not run migrations: %w", err)
	}
	return nil
}

func (s *PostgresStore) Ping(ctx context.Context) (storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	return s.pool.Ping(ctx)
}

func (s *PostgresStore) Close() {
	if s.pool != nil {
		s.pool.Close()
	}
}

func (s *PostgresStore) SaveWorkflow(ctx context.Context, workflow WorkflowRecord) (storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return s.writeTx(ctx, func(tx pgx.Tx) error { return saveWorkflow(ctx, tx, workflow) })
}

func saveWorkflow(ctx context.Context, db postgresWriter, workflow WorkflowRecord) error {
	query := `
		INSERT INTO workflows (id, name, description, status, created_at, started_at, finished_at, timeout, failure_policy, run_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, NULLIF($10,''))
		ON CONFLICT (id) DO UPDATE
		SET name = EXCLUDED.name, description = EXCLUDED.description, status = EXCLUDED.status,
		    started_at = EXCLUDED.started_at, finished_at = EXCLUDED.finished_at, timeout = EXCLUDED.timeout, failure_policy = EXCLUDED.failure_policy, run_id = EXCLUDED.run_id
	`
	_, err := db.Exec(ctx, query,
		workflow.ID,
		workflow.Name,
		workflow.Description,
		workflow.Status,
		workflow.CreatedAt,
		workflow.StartedAt,
		workflow.FinishedAt,
		int64(workflow.Timeout),
		workflow.FailurePolicy,
		workflow.RunID,
	)
	if err != nil {
		return fmt.Errorf("failed to save workflow: %w", err)
	}
	return nil
}

func (s *PostgresStore) UpdateWorkflow(ctx context.Context, workflow WorkflowRecord) (storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return updateWorkflow(ctx, s.pool, workflow)
}

func updateWorkflow(ctx context.Context, db postgresWriter, workflow WorkflowRecord) error {
	query := `
		UPDATE workflows
		SET name = $2, description = $3, status = $4, started_at = $5, finished_at = $6, timeout = $7, failure_policy = $8, run_id = NULLIF($9,'')
		WHERE id = $1
	`
	tag, err := db.Exec(ctx, query,
		workflow.ID,
		workflow.Name,
		workflow.Description,
		workflow.Status,
		workflow.StartedAt,
		workflow.FinishedAt,
		int64(workflow.Timeout),
		workflow.FailurePolicy,
		workflow.RunID,
	)
	if err != nil {
		return fmt.Errorf("failed to update workflow: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%w: workflow %s", ErrNotFound, workflow.ID)
	}
	return nil
}

func (s *PostgresStore) GetWorkflow(ctx context.Context, workflowID string) (_ WorkflowRecord, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	query := `
		SELECT id, name, COALESCE(description, ''), status, created_at, started_at, finished_at, timeout, failure_policy, COALESCE(run_id, '')
		FROM workflows
		WHERE id = $1
	`
	var w WorkflowRecord
	var timeout int64
	err := s.pool.QueryRow(ctx, query, workflowID).Scan(
		&w.ID,
		&w.Name,
		&w.Description,
		&w.Status,
		&w.CreatedAt,
		&w.StartedAt,
		&w.FinishedAt,
		&timeout,
		&w.FailurePolicy,
		&w.RunID,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return WorkflowRecord{}, fmt.Errorf("%w: workflow %s", ErrNotFound, workflowID)
		}
		return WorkflowRecord{}, fmt.Errorf("failed to get workflow: %w", err)
	}
	w.Timeout = time.Duration(timeout)
	return w, nil
}

func (s *PostgresStore) SaveTask(ctx context.Context, task TaskRecord) (storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return s.writeTx(ctx, func(tx pgx.Tx) error { return saveTask(ctx, tx, task) })
}

func saveTask(ctx context.Context, db postgresWriter, task TaskRecord) error {
	if task.Dependencies == nil {
		task.Dependencies = []string{}
	}
	fields, err := encodeJSONFields(task.Input, task.Output, task.OutputSchema, task.RetryPolicy, task.Options)
	if err != nil {
		return err
	}

	query := `
		INSERT INTO tasks (id, workflow_id, name, description, status, error, input, output, dependencies, created_at, started_at, finished_at, timeout, output_schema, agent_id, provider, model, retry_policy, attempt, requires_approval, failure_policy, execution_options, skip_reason)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23)
		ON CONFLICT (id, workflow_id) DO UPDATE
		SET name = EXCLUDED.name, description = EXCLUDED.description, status = EXCLUDED.status,
		    error = EXCLUDED.error, input = EXCLUDED.input, output = EXCLUDED.output,
		    dependencies = EXCLUDED.dependencies, started_at = EXCLUDED.started_at,
		    finished_at = EXCLUDED.finished_at, timeout = EXCLUDED.timeout,
		    output_schema = EXCLUDED.output_schema, agent_id = EXCLUDED.agent_id,
		    provider = EXCLUDED.provider, model = EXCLUDED.model,
		    retry_policy = EXCLUDED.retry_policy, attempt = EXCLUDED.attempt,
		    requires_approval = EXCLUDED.requires_approval, failure_policy = EXCLUDED.failure_policy,
			execution_options = EXCLUDED.execution_options, skip_reason = EXCLUDED.skip_reason
	`
	_, err = db.Exec(ctx, query,
		task.ID,
		task.WorkflowID,
		task.Name,
		task.Description,
		task.Status,
		task.Error,
		fields[0],
		fields[1],
		task.Dependencies,
		task.CreatedAt,
		task.StartedAt,
		task.FinishedAt,
		int64(task.Timeout),
		fields[2],
		task.AgentID,
		task.Provider,
		task.Model,
		fields[3],
		task.Attempt,
		task.RequiresApproval,
		task.FailurePolicy,
		fields[4],
		task.SkipReason,
	)
	if err != nil {
		return fmt.Errorf("failed to save task: %w", err)
	}
	return nil
}

func updateTask(ctx context.Context, db postgresWriter, task TaskRecord) error {
	if task.Dependencies == nil {
		task.Dependencies = []string{}
	}
	fields, err := encodeJSONFields(task.Input, task.Output, task.OutputSchema, task.RetryPolicy, task.Options)
	if err != nil {
		return err
	}

	query := `
		UPDATE tasks
		SET name = $3, description = $4, status = $5, error = $6, input = $7, output = $8, dependencies = $9, started_at = $10, finished_at = $11, timeout = $12, output_schema = $13, agent_id = $14, provider = $15, model = $16, retry_policy = $17, attempt = $18, requires_approval = $19, failure_policy = $20, execution_options = $21, skip_reason = $22
		WHERE id = $1 AND workflow_id = $2
	`
	tag, err := db.Exec(ctx, query,
		task.ID,
		task.WorkflowID,
		task.Name,
		task.Description,
		task.Status,
		task.Error,
		fields[0],
		fields[1],
		task.Dependencies,
		task.StartedAt,
		task.FinishedAt,
		int64(task.Timeout),
		fields[2],
		task.AgentID,
		task.Provider,
		task.Model,
		fields[3],
		task.Attempt,
		task.RequiresApproval,
		task.FailurePolicy,
		fields[4],
		task.SkipReason,
	)
	if err != nil {
		return fmt.Errorf("failed to update task: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%w: task %s in workflow %s", ErrNotFound, task.ID, task.WorkflowID)
	}
	return nil
}

const taskColumns = `id, workflow_id, name, COALESCE(description, ''), status, COALESCE(error, ''),
	input, output, dependencies, created_at, started_at, finished_at, timeout, output_schema,
	COALESCE(agent_id, ''), COALESCE(provider, ''), COALESCE(model, ''), retry_policy, attempt, requires_approval, failure_policy, execution_options, skip_reason`

func (s *PostgresStore) GetTask(ctx context.Context, workflowID string, taskID string) (_ TaskRecord, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	query := `
		SELECT ` + taskColumns + `
		FROM tasks
		WHERE id = $1 AND workflow_id = $2
	`
	t, err := scanTask(s.pool.QueryRow(ctx, query, taskID, workflowID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return TaskRecord{}, fmt.Errorf("%w: task %s", ErrNotFound, taskID)
		}
		return TaskRecord{}, fmt.Errorf("failed to get task: %w", err)
	}
	return t, nil
}

func scanTask(row interface{ Scan(...any) error }) (TaskRecord, error) {
	var t TaskRecord
	var inputJSON, outputJSON, schemaJSON, retryPolicyJSON, optionsJSON []byte
	var timeout int64
	err := row.Scan(
		&t.ID,
		&t.WorkflowID,
		&t.Name,
		&t.Description,
		&t.Status,
		&t.Error,
		&inputJSON,
		&outputJSON,
		&t.Dependencies,
		&t.CreatedAt,
		&t.StartedAt,
		&t.FinishedAt,
		&timeout,
		&schemaJSON,
		&t.AgentID,
		&t.Provider,
		&t.Model,
		&retryPolicyJSON,
		&t.Attempt,
		&t.RequiresApproval,
		&t.FailurePolicy,
		&optionsJSON,
		&t.SkipReason,
	)
	if err != nil {
		return TaskRecord{}, err
	}
	if err := decodeJSONFields(jsonField{inputJSON, &t.Input}, jsonField{outputJSON, &t.Output},
		jsonField{schemaJSON, &t.OutputSchema}, jsonField{retryPolicyJSON, &t.RetryPolicy},
		jsonField{optionsJSON, &t.Options}); err != nil {
		return TaskRecord{}, fmt.Errorf("decode task %q: %w", t.ID, err)
	}
	t.Timeout = time.Duration(timeout)
	return t, nil
}

func (s *PostgresStore) GetWorkflowTasks(ctx context.Context, workflowID string) (_ []TaskRecord, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	query := `
		SELECT ` + taskColumns + `
		FROM tasks
		WHERE workflow_id = $1
	`
	rows, err := s.pool.Query(ctx, query, workflowID)
	if err != nil {
		return nil, fmt.Errorf("failed to get workflow tasks: %w", err)
	}
	defer rows.Close()

	var tasks []TaskRecord
	for rows.Next() {
		task, err := scanTask(rows)
		if err != nil {
			return nil, fmt.Errorf("failed to scan task: %w", err)
		}
		tasks = append(tasks, task)
	}
	return tasks, rows.Err()
}

func (s *PostgresStore) ListTasksByStatus(ctx context.Context, statuses ...string) (_ []TaskRecord, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	query := `
		SELECT ` + taskColumns + `
		FROM tasks
		WHERE status = ANY($1::text[])
	`
	rows, err := s.pool.Query(ctx, query, statuses)
	if err != nil {
		return nil, fmt.Errorf("failed to list tasks by status: %w", err)
	}
	defer rows.Close()

	var tasks []TaskRecord
	for rows.Next() {
		task, err := scanTask(rows)
		if err != nil {
			return nil, fmt.Errorf("failed to scan task: %w", err)
		}
		tasks = append(tasks, task)
	}
	return tasks, rows.Err()
}

func (s *PostgresStore) DeleteTask(ctx context.Context, workflowID string, taskID string) (storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	query := `DELETE FROM tasks WHERE workflow_id = $1 AND id = $2`
	tag, err := s.pool.Exec(ctx, query, workflowID, taskID)
	if err != nil {
		return fmt.Errorf("failed to delete task: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%w: task %s in workflow %s", ErrNotFound, taskID, workflowID)
	}
	return nil
}

func (s *PostgresStore) SaveAgent(ctx context.Context, agent AgentRecord) (storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return saveAgent(ctx, s.pool, agent)
}

func saveAgent(ctx context.Context, db postgresWriter, agent AgentRecord) error {
	fields, err := encodeJSONFields(agent.Tools, agent.Config)
	if err != nil {
		return err
	}

	query := `
		INSERT INTO agents (id, name, description, role, system_prompt, model, provider, tools, config)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		ON CONFLICT (id) DO UPDATE
		SET name = $2, description = $3, role = $4, system_prompt = $5, model = $6, provider = $7, tools = $8, config = $9
	`
	_, err = db.Exec(ctx, query,
		agent.ID,
		agent.Name,
		agent.Description,
		agent.Role,
		agent.SystemPrompt,
		agent.Model,
		agent.Provider,
		fields[0],
		fields[1],
	)
	if err != nil {
		return fmt.Errorf("failed to save agent: %w", err)
	}
	return nil
}

func (s *PostgresStore) GetAgent(ctx context.Context, agentID string) (_ AgentRecord, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	query := `
		SELECT id, name, COALESCE(description, ''), role, COALESCE(system_prompt, ''), model, provider, tools, config
		FROM agents
		WHERE id = $1
	`
	var a AgentRecord
	var toolsJSON, configJSON []byte
	err := s.pool.QueryRow(ctx, query, agentID).Scan(
		&a.ID,
		&a.Name,
		&a.Description,
		&a.Role,
		&a.SystemPrompt,
		&a.Model,
		&a.Provider,
		&toolsJSON,
		&configJSON,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return AgentRecord{}, fmt.Errorf("%w: agent %s", ErrNotFound, agentID)
		}
		return AgentRecord{}, fmt.Errorf("failed to get agent: %w", err)
	}
	if err := decodeJSONFields(jsonField{toolsJSON, &a.Tools}, jsonField{configJSON, &a.Config}); err != nil {
		return AgentRecord{}, err
	}
	return a, nil
}

func (s *PostgresStore) ListAgents(ctx context.Context) (_ []AgentRecord, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	query := `
		SELECT id, name, COALESCE(description, ''), role, COALESCE(system_prompt, ''), model, provider, tools, config
		FROM agents
	`
	rows, err := s.pool.Query(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("failed to list agents: %w", err)
	}
	defer rows.Close()

	var agents []AgentRecord
	for rows.Next() {
		var a AgentRecord
		var toolsJSON, configJSON []byte
		err := rows.Scan(
			&a.ID,
			&a.Name,
			&a.Description,
			&a.Role,
			&a.SystemPrompt,
			&a.Model,
			&a.Provider,
			&toolsJSON,
			&configJSON,
		)
		if err != nil {
			return nil, fmt.Errorf("failed to scan agent: %w", err)
		}
		if err := decodeJSONFields(jsonField{toolsJSON, &a.Tools}, jsonField{configJSON, &a.Config}); err != nil {
			return nil, err
		}
		agents = append(agents, a)
	}
	return agents, rows.Err()
}

func (s *PostgresStore) SaveArtifact(ctx context.Context, artifact ArtifactRecord) (storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return s.writeTx(ctx, func(tx pgx.Tx) error { return saveArtifact(ctx, tx, artifact) })
}

func saveArtifact(ctx context.Context, db postgresWriter, artifact ArtifactRecord) error {
	fields, err := encodeJSONFields(artifact.Data, artifact.Metadata)
	if err != nil {
		return err
	}

	query := `
		INSERT INTO artifacts (id, workflow_id, task_id, name, type, data, metadata, created_at, run_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, NULLIF($9,''))
		ON CONFLICT (id) DO UPDATE
		SET name = $4, type = $5, data = $6, metadata = $7
	`
	_, err = db.Exec(ctx, query,
		artifact.ID,
		artifact.WorkflowID,
		artifact.TaskID,
		artifact.Name,
		artifact.Type,
		fields[0],
		fields[1],
		artifact.CreatedAt,
		artifact.RunID,
	)
	if err != nil {
		return fmt.Errorf("failed to save artifact: %w", err)
	}
	return nil
}

func (s *PostgresStore) GetArtifact(ctx context.Context, artifactID string) (_ ArtifactRecord, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	query := `
		SELECT id, workflow_id, task_id, name, type, data, metadata, created_at, COALESCE(run_id, '')
		FROM artifacts
		WHERE id = $1
	`
	var a ArtifactRecord
	var dataJSON, metadataJSON []byte
	err := s.pool.QueryRow(ctx, query, artifactID).Scan(
		&a.ID,
		&a.WorkflowID,
		&a.TaskID,
		&a.Name,
		&a.Type,
		&dataJSON,
		&metadataJSON,
		&a.CreatedAt,
		&a.RunID,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ArtifactRecord{}, fmt.Errorf("%w: artifact %s", ErrNotFound, artifactID)
		}
		return ArtifactRecord{}, fmt.Errorf("failed to get artifact: %w", err)
	}
	if err := decodeJSONFields(jsonField{dataJSON, &a.Data}, jsonField{metadataJSON, &a.Metadata}); err != nil {
		return ArtifactRecord{}, err
	}
	return a, nil
}

func (s *PostgresStore) ListArtifactsByWorkflow(ctx context.Context, workflowID string) (_ []ArtifactRecord, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	query := `
		SELECT id, workflow_id, task_id, name, type, data, metadata, created_at, COALESCE(run_id, '')
		FROM artifacts
		WHERE workflow_id = $1
	`
	rows, err := s.pool.Query(ctx, query, workflowID)
	if err != nil {
		return nil, fmt.Errorf("failed to list artifacts: %w", err)
	}
	defer rows.Close()

	var artifacts []ArtifactRecord
	for rows.Next() {
		var a ArtifactRecord
		var dataJSON, metadataJSON []byte
		err := rows.Scan(
			&a.ID,
			&a.WorkflowID,
			&a.TaskID,
			&a.Name,
			&a.Type,
			&dataJSON,
			&metadataJSON,
			&a.CreatedAt,
			&a.RunID,
		)
		if err != nil {
			return nil, fmt.Errorf("failed to scan artifact: %w", err)
		}
		if err := decodeJSONFields(jsonField{dataJSON, &a.Data}, jsonField{metadataJSON, &a.Metadata}); err != nil {
			return nil, err
		}
		artifacts = append(artifacts, a)
	}
	return artifacts, nil
}

func (s *PostgresStore) SaveCheckpoint(ctx context.Context, checkpoint CheckpointRecord) (storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if checkpoint.RunID == "" {
		return saveCheckpoint(ctx, s.pool, checkpoint)
	}
	return s.writeTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `INSERT INTO execution_checkpoints (run_id,state_data,created_at)
			SELECT id,$2,$3 FROM execution_runs WHERE id=$1 AND workflow_id=$4 AND status='RUNNING'`,
			checkpoint.RunID, checkpoint.StateData, checkpoint.Timestamp, checkpoint.WorkflowID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrConflict
		}
		var projected bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT FROM workflows WHERE id=$1 AND run_id=$2)", checkpoint.WorkflowID, checkpoint.RunID).Scan(&projected); err != nil {
			return err
		}
		if !projected {
			return nil
		}
		return saveCheckpoint(ctx, tx, checkpoint)
	})
}

func saveCheckpoint(ctx context.Context, db postgresWriter, checkpoint CheckpointRecord) error {
	query := `
		INSERT INTO checkpoints (workflow_id, state_data, timestamp)
		VALUES ($1, $2, $3)
	`
	_, err := db.Exec(ctx, query,
		checkpoint.WorkflowID,
		checkpoint.StateData,
		checkpoint.Timestamp,
	)
	if err != nil {
		return fmt.Errorf("failed to save checkpoint: %w", err)
	}
	return nil
}

func (s *PostgresStore) GetLatestCheckpoint(ctx context.Context, workflowID string) (_ CheckpointRecord, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	query := `
		SELECT workflow_id, state_data, timestamp
		FROM checkpoints
		WHERE workflow_id = $1
		ORDER BY timestamp DESC
		LIMIT 1
	`
	var cp CheckpointRecord
	err := s.pool.QueryRow(ctx, query, workflowID).Scan(
		&cp.WorkflowID,
		&cp.StateData,
		&cp.Timestamp,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return CheckpointRecord{}, fmt.Errorf("%w: checkpoint for workflow %s", ErrNotFound, workflowID)
		}
		return CheckpointRecord{}, fmt.Errorf("failed to get latest checkpoint: %w", err)
	}
	return cp, nil
}

func (s *PostgresStore) DeleteWorkflow(ctx context.Context, workflowID string) (storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return s.writeTx(ctx, func(tx pgx.Tx) error {
		if err := lockWorkflow(ctx, tx, workflowID); err != nil {
			return err
		}
		if err := clearExecution(ctx, tx, workflowID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "DELETE FROM event_logs WHERE workflow_id = $1 AND run_id IS NULL", workflowID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "DELETE FROM workflows WHERE id = $1", workflowID)
		return err
	})
}

func lockWorkflow(ctx context.Context, tx pgx.Tx, id string) error {
	var locked string
	return tx.QueryRow(ctx, "SELECT id FROM workflows WHERE id=$1 FOR UPDATE", id).Scan(&locked)
}

func (s *PostgresStore) SaveEvent(ctx context.Context, event EventRecord) (storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return s.writeTx(ctx, func(tx pgx.Tx) error { return saveEvent(ctx, tx, event) })
}

// Serialize sequence allocation and commit so cursor readers cannot miss a lower
// sequence from a transaction that commits after a higher one.
func saveEvent(ctx context.Context, db postgresWriter, event EventRecord) error {
	payload, err := encodeJSONFields(event.Payload)
	if err != nil {
		return err
	}
	_, err = db.Exec(ctx, `WITH inserted AS (
			INSERT INTO event_logs (id,type,workflow_id,task_id,severity,message,payload,timestamp,run_id)
			SELECT $1,$2,$3,NULLIF($4,''),$5,$6,$7,$8,NULLIF($9,'')
			FROM pg_advisory_xact_lock(hashtext(current_database()),hashtext(current_schema() || '/events'))
			ON CONFLICT (id) DO NOTHING
			RETURNING type, payload, run_id
		)
		INSERT INTO model_token_totals (model, prompt_tokens, completion_tokens, total_tokens)
		SELECT COALESCE(NULLIF(payload->>'model', ''), 'unknown'),
		       event_token_count(payload, 'prompt_tokens'),
		       event_token_count(payload, 'completion_tokens'),
		       event_token_count(payload, 'total_tokens')
		FROM inserted WHERE type = 'TASK_TOKEN_USAGE' AND run_id IS NOT NULL
		ON CONFLICT (model) DO UPDATE SET
		    prompt_tokens = model_token_totals.prompt_tokens + EXCLUDED.prompt_tokens,
		    completion_tokens = model_token_totals.completion_tokens + EXCLUDED.completion_tokens,
		    total_tokens = model_token_totals.total_tokens + EXCLUDED.total_tokens`,
		event.ID, event.Type, event.WorkflowID, event.TaskID, event.Severity, event.Message, payload[0], event.Timestamp, event.RunID)
	return err
}

func (s *PostgresStore) ListEvents(ctx context.Context, workflowID string, limit int) (_ []EventRecord, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return s.listEvents(ctx, workflowID, "", limit)
}

func (s *PostgresStore) listEvents(ctx context.Context, workflowID, runID string, limit int) ([]EventRecord, error) {
	if limit <= 0 {
		limit = 200
	}

	query := `
		SELECT id, type, workflow_id, COALESCE(task_id, ''), severity, message, payload, timestamp, COALESCE(run_id,'')
		FROM event_logs
		WHERE ($1 = '' OR workflow_id = $1) AND ($3 = '' OR run_id = $3)
		ORDER BY timestamp DESC,id DESC
		LIMIT $2
	`
	rows, err := s.pool.Query(ctx, query, workflowID, limit, runID)
	if err != nil {
		return nil, fmt.Errorf("failed to list events: %w", err)
	}
	records, err := scanEventRows(rows, false)
	slices.Reverse(records)
	return records, err
}

func (s *PostgresStore) ListAllArtifacts(ctx context.Context) (_ []ArtifactRecord, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	query := `
		SELECT id, workflow_id, task_id, name, type, data, metadata, created_at, COALESCE(run_id, '')
		FROM artifacts
		ORDER BY created_at DESC
	`
	rows, err := s.pool.Query(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("failed to list all artifacts: %w", err)
	}
	defer rows.Close()

	var artifacts []ArtifactRecord
	for rows.Next() {
		var a ArtifactRecord
		var dataJSON, metadataJSON []byte
		err := rows.Scan(
			&a.ID,
			&a.WorkflowID,
			&a.TaskID,
			&a.Name,
			&a.Type,
			&dataJSON,
			&metadataJSON,
			&a.CreatedAt,
			&a.RunID,
		)
		if err != nil {
			return nil, fmt.Errorf("failed to scan artifact: %w", err)
		}
		if err := decodeJSONFields(jsonField{dataJSON, &a.Data}, jsonField{metadataJSON, &a.Metadata}); err != nil {
			return nil, err
		}
		artifacts = append(artifacts, a)
	}
	return artifacts, nil
}

func (s *PostgresStore) ListWorkflows(ctx context.Context) (_ []WorkflowRecord, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	query := `
		SELECT id, name, COALESCE(description, ''), status, created_at, started_at, finished_at, timeout, failure_policy, COALESCE(run_id, ''),
			COALESCE(task_counts.total, 0)
		FROM workflows
		LEFT JOIN (SELECT workflow_id, count(*) AS total FROM tasks GROUP BY workflow_id) task_counts
		ON task_counts.workflow_id = workflows.id
	`
	rows, err := s.pool.Query(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("failed to list workflows: %w", err)
	}
	return scanWorkflowRows(rows)
}

func scanWorkflowRows(rows pgx.Rows) ([]WorkflowRecord, error) {
	defer rows.Close()

	workflows := []WorkflowRecord{}
	for rows.Next() {
		var w WorkflowRecord
		var timeout int64
		err := rows.Scan(
			&w.ID,
			&w.Name,
			&w.Description,
			&w.Status,
			&w.CreatedAt,
			&w.StartedAt,
			&w.FinishedAt,
			&timeout,
			&w.FailurePolicy,
			&w.RunID,
			&w.TaskCount,
		)
		if err != nil {
			return nil, fmt.Errorf("failed to scan workflow: %w", err)
		}
		w.Timeout = time.Duration(timeout)
		workflows = append(workflows, w)
	}
	return workflows, rows.Err()
}
