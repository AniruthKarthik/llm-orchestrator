CREATE TABLE event_triggers (
    id TEXT NOT NULL PRIMARY KEY,
    name TEXT NOT NULL DEFAULT '',
    source TEXT NOT NULL,
    event_type TEXT NOT NULL DEFAULT '',
    workflow_id TEXT NOT NULL,
    secret_ref TEXT NOT NULL DEFAULT '',
    enabled BOOLEAN NOT NULL DEFAULT TRUE,
    cursor TEXT NOT NULL DEFAULT '',
    subscription_id TEXT NOT NULL DEFAULT '',
    subscription_expires_at TIMESTAMPTZ,
    max_skew_seconds INT NOT NULL DEFAULT 300,
    created_by TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE trigger_deliveries (
    id TEXT NOT NULL PRIMARY KEY,
    trigger_id TEXT NOT NULL REFERENCES event_triggers(id) ON DELETE CASCADE,
    source TEXT NOT NULL,
    delivery_id TEXT NOT NULL,
    event_type TEXT NOT NULL DEFAULT '',
    run_id TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL,
    error TEXT NOT NULL DEFAULT '',
    received_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (trigger_id, delivery_id)
);

CREATE INDEX trigger_deliveries_lookup_idx
    ON trigger_deliveries (trigger_id, received_at DESC);

