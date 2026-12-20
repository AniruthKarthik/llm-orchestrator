CREATE TABLE connector_grants (
    id TEXT PRIMARY KEY,
    provider TEXT NOT NULL,
    grant_type TEXT NOT NULL,
    owner_member_id TEXT NOT NULL DEFAULT '',
    account_label TEXT NOT NULL DEFAULT '',
    auth_url TEXT NOT NULL DEFAULT '',
    token_url TEXT NOT NULL DEFAULT '',
    client_id TEXT NOT NULL DEFAULT '',
    client_secret_ref TEXT NOT NULL DEFAULT '',
    credential_id TEXT NOT NULL DEFAULT '',
    requested_scopes JSONB NOT NULL DEFAULT '[]',
    granted_scopes JSONB NOT NULL DEFAULT '[]',
    status TEXT NOT NULL DEFAULT 'PENDING',
    health_message TEXT NOT NULL DEFAULT '',
    expires_at TIMESTAMPTZ,
    last_refreshed_at TIMESTAMPTZ,
    last_checked_at TIMESTAMPTZ,
    created_by TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX connector_grants_owner_idx ON connector_grants (grant_type, owner_member_id);

