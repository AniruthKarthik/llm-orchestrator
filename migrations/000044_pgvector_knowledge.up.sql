-- Best-effort pgvector extension enablement in shared public schema so dropping
-- one workspace schema with CASCADE never drops the extension for other schemas.
DO $$
BEGIN
    PERFORM pg_advisory_xact_lock(hashtext('llm_orchestrator_ext_vector'));
    CREATE EXTENSION IF NOT EXISTS vector WITH SCHEMA public;
EXCEPTION
    WHEN OTHERS THEN
        NULL;
END $$;

ALTER TABLE knowledge_chunks
    ADD COLUMN IF NOT EXISTS embedding real[];

