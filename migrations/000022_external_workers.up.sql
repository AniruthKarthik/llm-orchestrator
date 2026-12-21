CREATE TABLE external_workers (
    id TEXT PRIMARY KEY,
    key_digest TEXT NOT NULL UNIQUE,
    action_type TEXT NOT NULL,
    allowed_destinations JSONB NOT NULL DEFAULT '[]'::jsonb,
    max_output_bytes INTEGER NOT NULL DEFAULT 65536,
    max_timeout_ms INTEGER NOT NULL DEFAULT 30000,
    revoked BOOLEAN NOT NULL DEFAULT false,
    created_by TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    revoked_at TIMESTAMPTZ
);

CREATE TABLE worker_assignments (
    id TEXT PRIMARY KEY,
    worker_id TEXT NOT NULL DEFAULT '',
    action_type TEXT NOT NULL,
    run_id TEXT NOT NULL DEFAULT '',
    workflow_id TEXT NOT NULL DEFAULT '',
    task_id TEXT NOT NULL DEFAULT '',
    lease_epoch INTEGER NOT NULL DEFAULT 0,
    status TEXT NOT NULL,
    input JSONB NOT NULL DEFAULT '{}'::jsonb,
    output JSONB,
    error TEXT NOT NULL DEFAULT '',
    destination TEXT NOT NULL DEFAULT '',
    scratch_scope TEXT NOT NULL DEFAULT '',
    deadline TIMESTAMPTZ NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    claimed_at TIMESTAMPTZ,
    finished_at TIMESTAMPTZ
);
CREATE INDEX worker_assignments_queue_idx ON worker_assignments (action_type, status, created_at);
CREATE INDEX worker_assignments_worker_idx ON worker_assignments (worker_id, status);
CREATE INDEX worker_assignments_run_idx ON worker_assignments (run_id);

