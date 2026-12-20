CREATE TABLE files (
    id text PRIMARY KEY,
    version integer NOT NULL,
    revoked boolean NOT NULL DEFAULT false,
    expires_at timestamptz NOT NULL
);
CREATE TABLE file_versions (
    id text NOT NULL REFERENCES files(id) ON DELETE CASCADE,
    version integer NOT NULL,
    metadata jsonb NOT NULL,
    expires_at timestamptz NOT NULL,
    data bytea NOT NULL CHECK (octet_length(data) <= 8388608),
    PRIMARY KEY (id,version)
);
CREATE INDEX files_expiry ON files (expires_at);

CREATE INDEX file_versions_expiry ON file_versions(expires_at);
