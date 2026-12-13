CREATE TABLE execution_runs (
    id TEXT PRIMARY KEY,
    workflow_id TEXT NOT NULL,
    parent_id TEXT,
    status TEXT NOT NULL,
    definition JSONB NOT NULL,
    projected BOOLEAN NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    started_at TIMESTAMPTZ,
    finished_at TIMESTAMPTZ,
    error TEXT NOT NULL DEFAULT '',
    UNIQUE (workflow_id, id),
    FOREIGN KEY (workflow_id, parent_id) REFERENCES execution_runs(workflow_id, id)
);

CREATE INDEX execution_runs_history_idx ON execution_runs (created_at DESC, id DESC);
CREATE INDEX execution_runs_workflow_history_idx ON execution_runs (workflow_id, created_at DESC, id DESC);

CREATE TABLE execution_tasks (
    run_id TEXT NOT NULL REFERENCES execution_runs(id),
    task_id TEXT NOT NULL,
    state JSONB NOT NULL,
    PRIMARY KEY (run_id, task_id)
);

CREATE TABLE execution_attempts (
    run_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    attempt INTEGER NOT NULL,
    state JSONB NOT NULL,
    PRIMARY KEY (run_id, task_id, attempt),
    FOREIGN KEY (run_id, task_id) REFERENCES execution_tasks(run_id, task_id)
);

CREATE TABLE execution_artifacts (
    run_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    id TEXT NOT NULL,
    data JSONB NOT NULL,
    PRIMARY KEY (run_id, id),
    FOREIGN KEY (run_id, task_id) REFERENCES execution_tasks(run_id, task_id)
);

CREATE TABLE execution_checkpoints (
    run_id TEXT NOT NULL REFERENCES execution_runs(id),
    id BIGSERIAL,
    state_data BYTEA NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (run_id, id)
);

CREATE TABLE execution_approvals (
    id TEXT PRIMARY KEY,
    run_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    state JSONB NOT NULL,
    FOREIGN KEY (run_id, task_id) REFERENCES execution_tasks(run_id, task_id)
);
CREATE INDEX execution_approvals_run_idx ON execution_approvals (run_id);

ALTER TABLE workflows ADD COLUMN run_id TEXT REFERENCES execution_runs(id);
ALTER TABLE event_logs ADD COLUMN run_id TEXT REFERENCES execution_runs(id);
CREATE INDEX event_logs_run_idx ON event_logs (run_id, timestamp DESC, id DESC);
ALTER TABLE artifacts ADD COLUMN run_id TEXT REFERENCES execution_runs(id);

-- Prior releases used one artifact projection per workflow. Preserve its ownership as recorded.
CREATE TABLE legacy_execution_artifacts (
    id TEXT PRIMARY KEY,
    workflow_id TEXT NOT NULL,
    data JSONB NOT NULL
);
INSERT INTO legacy_execution_artifacts (id, workflow_id, data)
SELECT id, workflow_id, jsonb_build_object('id', id, 'workflowId', workflow_id, 'taskId', task_id,
    'name', name, 'type', type, 'data', data, 'metadata', metadata, 'createdAt', created_at)
FROM artifacts WHERE run_id IS NULL;
CREATE INDEX legacy_execution_artifacts_workflow_idx ON legacy_execution_artifacts (workflow_id);
