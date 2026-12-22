-- Older readers cannot enforce lineage and connector identity. Preserve the
-- records while disabling retrieval of content those readers cannot verify.
UPDATE knowledge_documents SET status = 'REVOKED'
WHERE status <> 'DELETED'
  AND (provenance IS NULL OR provenance ? 'parentId' OR provenance ? 'file' OR connector_id <> '');
ALTER TABLE knowledge_documents DROP COLUMN IF EXISTS provenance;
