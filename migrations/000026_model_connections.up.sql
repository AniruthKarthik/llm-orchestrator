CREATE TABLE model_connections (
    id TEXT PRIMARY KEY,
    provider TEXT NOT NULL,
    account_type TEXT NOT NULL DEFAULT 'api_key',
    endpoint TEXT NOT NULL DEFAULT '',
    credential_id TEXT NOT NULL DEFAULT '',
    privacy TEXT NOT NULL DEFAULT 'standard',
    models JSONB NOT NULL DEFAULT '[]',
    capabilities JSONB NOT NULL DEFAULT '{}',
    max_latency_ms INTEGER NOT NULL DEFAULT 0,
    cost_per_1k_usd DOUBLE PRECISION NOT NULL DEFAULT 0,
    rate_limit_rps DOUBLE PRECISION NOT NULL DEFAULT 0,
    rate_limit_burst INTEGER NOT NULL DEFAULT 0,
    allowed_fallbacks JSONB NOT NULL DEFAULT '[]',
    entitlement_status TEXT NOT NULL DEFAULT 'UNVERIFIED',
    entitlement_message TEXT NOT NULL DEFAULT '',
    enabled BOOLEAN NOT NULL DEFAULT TRUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

