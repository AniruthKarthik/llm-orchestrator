-- NULL identifies publications whose lineage cannot be established from legacy rows.
ALTER TABLE knowledge_documents ADD COLUMN IF NOT EXISTS provenance JSONB;
