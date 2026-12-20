CREATE TABLE action_effects (
    idempotency_key TEXT PRIMARY KEY,
    run_id TEXT NOT NULL REFERENCES execution_runs(id),
    workflow_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    approval_id TEXT NOT NULL DEFAULT '',
    category TEXT NOT NULL,
    operation TEXT NOT NULL,
    destination TEXT NOT NULL DEFAULT '',
    scope TEXT NOT NULL DEFAULT '',
    param_digest TEXT NOT NULL,
    status TEXT NOT NULL,
    external_ref TEXT NOT NULL DEFAULT '',
    result JSONB,
    error TEXT NOT NULL DEFAULT '',
    attempts INTEGER NOT NULL DEFAULT 1,
    requested_by TEXT NOT NULL DEFAULT '',
    resolved_by TEXT NOT NULL DEFAULT '',
    resolution TEXT NOT NULL DEFAULT '',
    resolution_reason TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX action_effects_run_idx ON action_effects (run_id, updated_at DESC);
CREATE INDEX action_effects_status_idx ON action_effects (status, updated_at DESC);
CREATE INDEX execution_approvals_status_idx ON execution_approvals ((state->>'status'), id);

