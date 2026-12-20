CREATE TABLE tool_actions (
    name TEXT PRIMARY KEY,
    description TEXT NOT NULL DEFAULT '',
    method TEXT NOT NULL,
    base_url TEXT NOT NULL,
    path_template TEXT NOT NULL DEFAULT '',
    allowed_hosts JSONB NOT NULL DEFAULT '[]'::jsonb,
    input_schema JSONB NOT NULL DEFAULT '{}'::jsonb,
    output_schema JSONB NOT NULL DEFAULT '{}'::jsonb,
    credential_id TEXT NOT NULL DEFAULT '',
    auth_header TEXT NOT NULL DEFAULT 'Authorization',
    auth_scheme TEXT NOT NULL DEFAULT 'Bearer',
    side_effect BOOLEAN NOT NULL DEFAULT false,
    category TEXT NOT NULL DEFAULT '',
    allowed_agents JSONB NOT NULL DEFAULT '[]'::jsonb,
    max_response_bytes INTEGER NOT NULL DEFAULT 65536,
    timeout_ms INTEGER NOT NULL DEFAULT 15000,
    created_by TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

