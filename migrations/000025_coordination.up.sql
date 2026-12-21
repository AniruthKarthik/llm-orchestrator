CREATE TABLE coordination_handoffs (
    id TEXT PRIMARY KEY,
    parent_run_id TEXT NOT NULL,
    child_run_id TEXT NOT NULL,
    depth INTEGER NOT NULL DEFAULT 1,
    capability TEXT NOT NULL,
    selected_agent_id TEXT NOT NULL,
    selected_agent_version INTEGER NOT NULL,
    goal TEXT NOT NULL,
    reason TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL,
    output JSONB,
    error TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    finished_at TIMESTAMPTZ
);
CREATE INDEX coordination_handoffs_parent_idx ON coordination_handoffs (parent_run_id, created_at);
CREATE INDEX coordination_handoffs_child_idx ON coordination_handoffs (child_run_id);

