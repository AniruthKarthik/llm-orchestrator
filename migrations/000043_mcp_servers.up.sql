CREATE TABLE mcp_servers (
    id text PRIMARY KEY,
    transport text NOT NULL,
    endpoint text NOT NULL DEFAULT '',
    command text NOT NULL DEFAULT '',
    args jsonb NOT NULL DEFAULT '[]'::jsonb,
    allowed_hosts jsonb NOT NULL DEFAULT '[]'::jsonb,
    allowed_commands jsonb NOT NULL DEFAULT '[]'::jsonb,
    env_allowlist jsonb NOT NULL DEFAULT '[]'::jsonb,
    credential_id text NOT NULL DEFAULT '',
    protocol_version text NOT NULL DEFAULT '2025-03-26',
    timeout_ms integer NOT NULL DEFAULT 15000,
    default_side_effect boolean NOT NULL DEFAULT true,
    read_only_tools jsonb NOT NULL DEFAULT '[]'::jsonb,
    enabled boolean NOT NULL DEFAULT true,
    created_by text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    revision text NOT NULL
);

