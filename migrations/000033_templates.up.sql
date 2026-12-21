CREATE TABLE template_versions (
    id TEXT NOT NULL,
    version INT NOT NULL,
    status TEXT NOT NULL DEFAULT 'DRAFT',
    spec JSONB NOT NULL,
    checksum TEXT NOT NULL,
    created_by TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    published_at TIMESTAMPTZ,
    PRIMARY KEY (id, version)
);

CREATE TABLE template_heads (
    id TEXT NOT NULL PRIMARY KEY,
    current_version INT NOT NULL,
    previous_version INT NOT NULL DEFAULT 0,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    FOREIGN KEY (id, current_version) REFERENCES template_versions(id, version)
);

CREATE TABLE template_instances (
    id TEXT NOT NULL PRIMARY KEY,
    template_id TEXT NOT NULL,
    template_version INT NOT NULL,
    workflow_id TEXT NOT NULL UNIQUE REFERENCES workflows(id) ON DELETE CASCADE,
    pinned BOOLEAN NOT NULL DEFAULT TRUE,
    connection_bindings JSONB NOT NULL DEFAULT '{}',
    created_by TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    FOREIGN KEY (template_id, template_version) REFERENCES template_versions(id, version)
);

CREATE INDEX template_instances_tpl_idx ON template_instances (template_id, template_version);

