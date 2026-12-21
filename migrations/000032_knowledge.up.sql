CREATE TABLE knowledge_documents (
    id TEXT NOT NULL PRIMARY KEY,
    source_type TEXT NOT NULL,
    source_id TEXT NOT NULL,
    title TEXT NOT NULL DEFAULT '',
    revision TEXT NOT NULL DEFAULT '',
    source_url TEXT NOT NULL DEFAULT '',
    connector_id TEXT NOT NULL DEFAULT '',
    allowed_members JSONB NOT NULL DEFAULT '[]',
    allowed_roles JSONB NOT NULL DEFAULT '[]',
    status TEXT NOT NULL DEFAULT 'ACTIVE',
    content_hash TEXT NOT NULL DEFAULT '',
    indexed_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (source_type, source_id)
);

CREATE TABLE knowledge_chunks (
    id TEXT NOT NULL PRIMARY KEY,
    document_id TEXT NOT NULL REFERENCES knowledge_documents(id) ON DELETE CASCADE,
    chunk_index INT NOT NULL,
    location TEXT NOT NULL DEFAULT '',
    text TEXT NOT NULL,
    token_count INT NOT NULL DEFAULT 0,
    UNIQUE (document_id, chunk_index)
);

CREATE INDEX knowledge_chunks_doc_idx ON knowledge_chunks (document_id, chunk_index);

