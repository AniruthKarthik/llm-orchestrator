CREATE TABLE workspace_budget (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    max_concurrent_runs INTEGER NOT NULL DEFAULT 0,
    max_tokens_per_day BIGINT NOT NULL DEFAULT 0,
    max_spend_usd_micros BIGINT NOT NULL DEFAULT 0,
    updated_by TEXT NOT NULL DEFAULT '',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE usage_reservations (
    id TEXT PRIMARY KEY,
    run_id TEXT NOT NULL,
    workflow_id TEXT NOT NULL,
    task_id TEXT NOT NULL DEFAULT '',
    day DATE NOT NULL,
    reserved_tokens BIGINT NOT NULL DEFAULT 0,
    actual_tokens BIGINT NOT NULL DEFAULT 0,
    reserved_usd_micros BIGINT NOT NULL DEFAULT 0,
    actual_usd_micros BIGINT NOT NULL DEFAULT 0,
    priced BOOLEAN NOT NULL DEFAULT false,
    status TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX usage_reservations_day_idx ON usage_reservations (day, status);
CREATE INDEX usage_reservations_run_idx ON usage_reservations (run_id);

