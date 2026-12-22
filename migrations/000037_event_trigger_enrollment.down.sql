ALTER TABLE event_triggers
    DROP COLUMN IF EXISTS execution_actor_digest,
    DROP COLUMN IF EXISTS execution_actor;
