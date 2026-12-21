CREATE TABLE domain_memories (
    id TEXT NOT NULL,
    scope TEXT NOT NULL,
    scope_id TEXT NOT NULL DEFAULT '',
    kind TEXT NOT NULL,
    record_key TEXT NOT NULL,
    version INT NOT NULL DEFAULT 1,
    data JSONB NOT NULL,
    tags JSONB NOT NULL DEFAULT '[]',
    provenance JSONB NOT NULL DEFAULT '{}',
    dedupe_hash TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at TIMESTAMPTZ,
    PRIMARY KEY (id),
    UNIQUE (scope, scope_id, kind, record_key)
);

CREATE INDEX domain_memories_lookup_idx
    ON domain_memories (scope, scope_id, kind, updated_at DESC);

