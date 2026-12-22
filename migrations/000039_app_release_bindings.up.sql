ALTER TABLE app_releases ADD COLUMN IF NOT EXISTS connection_bindings JSONB;

-- Existing template instances can change, so they cannot prove historical bindings.
UPDATE app_releases AS r
SET connection_bindings = '{}'::jsonb
FROM template_versions AS t
WHERE r.connection_bindings IS NULL
  AND t.id = r.template_id AND t.version = r.template_version AND t.status = 'PUBLISHED'
  AND COALESCE(t.spec->'requiredConnections', '[]'::jsonb) = '[]'::jsonb
  AND jsonb_typeof(t.spec->'workflow'->'tasks') = 'array'
  AND NOT EXISTS (
      SELECT 1 FROM jsonb_array_elements(
          CASE WHEN jsonb_typeof(t.spec->'workflow'->'tasks') = 'array'
               THEN t.spec->'workflow'->'tasks' ELSE '[]'::jsonb END
      ) AS old_task(task)
      WHERE jsonb_typeof(task) <> 'object' OR COALESCE(task->>'connectionAlias', '') <> ''
  );
