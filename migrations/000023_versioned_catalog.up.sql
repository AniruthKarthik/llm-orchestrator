CREATE TABLE skill_versions (
    id TEXT NOT NULL,
    version INTEGER NOT NULL,
    status TEXT NOT NULL,
    spec JSONB NOT NULL,
    created_by TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    published_at TIMESTAMPTZ,
    PRIMARY KEY (id, version)
);

CREATE TABLE skill_heads (
    id TEXT PRIMARY KEY,
    published_version INTEGER NOT NULL,
    FOREIGN KEY (id, published_version) REFERENCES skill_versions(id, version)
);

CREATE TABLE agent_versions (
    id TEXT NOT NULL,
    version INTEGER NOT NULL,
    status TEXT NOT NULL,
    spec JSONB NOT NULL,
    created_by TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    published_at TIMESTAMPTZ,
    PRIMARY KEY (id, version)
);

CREATE TABLE agent_heads (
    id TEXT PRIMARY KEY,
    published_version INTEGER NOT NULL,
    FOREIGN KEY (id, published_version) REFERENCES agent_versions(id, version)
);

