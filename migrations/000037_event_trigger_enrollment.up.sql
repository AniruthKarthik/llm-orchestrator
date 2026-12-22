ALTER TABLE event_triggers
    ADD COLUMN IF NOT EXISTS execution_actor TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS execution_actor_digest TEXT NOT NULL DEFAULT '';
