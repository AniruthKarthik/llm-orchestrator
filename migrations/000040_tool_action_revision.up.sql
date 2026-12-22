ALTER TABLE tool_actions ADD COLUMN IF NOT EXISTS action_revision TEXT;
UPDATE tool_actions SET action_revision = gen_random_uuid()::text WHERE action_revision IS NULL;
ALTER TABLE tool_actions ALTER COLUMN action_revision SET DEFAULT gen_random_uuid()::text;
ALTER TABLE tool_actions ALTER COLUMN action_revision SET NOT NULL;
