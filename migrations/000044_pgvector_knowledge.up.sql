-- Best-effort pgvector extension enablement (succeeds cleanly on plain postgres:17-alpine too).
DO $$
BEGIN
    CREATE EXTENSION IF NOT EXISTS vector;
EXCEPTION
    WHEN OTHERS THEN
        NULL;
END $$;

ALTER TABLE knowledge_chunks
    ADD COLUMN IF NOT EXISTS embedding real[];

