CREATE TABLE published_apps (
    slug TEXT NOT NULL PRIMARY KEY,
    title TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    mode TEXT NOT NULL,
    template_id TEXT NOT NULL,
    active_version INT NOT NULL DEFAULT 0,
    previous_version INT NOT NULL DEFAULT 0,
    status TEXT NOT NULL DEFAULT 'ACTIVE',
    token_digest TEXT NOT NULL,
    created_by TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE app_releases (
    slug TEXT NOT NULL REFERENCES published_apps(slug) ON DELETE CASCADE,
    release_version INT NOT NULL,
    template_id TEXT NOT NULL,
    template_version INT NOT NULL,
    workflow_id TEXT NOT NULL,
    allowed_inputs JSONB NOT NULL DEFAULT '{}',
    allowed_outputs JSONB NOT NULL DEFAULT '[]',
    allow_artifacts BOOLEAN NOT NULL DEFAULT TRUE,
    allow_files BOOLEAN NOT NULL DEFAULT TRUE,
    created_by TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (slug, release_version)
);

CREATE TABLE app_runs (
    run_id TEXT NOT NULL PRIMARY KEY,
    slug TEXT NOT NULL REFERENCES published_apps(slug) ON DELETE CASCADE,
    release_version INT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX app_runs_slug_idx ON app_runs (slug, created_at DESC);

