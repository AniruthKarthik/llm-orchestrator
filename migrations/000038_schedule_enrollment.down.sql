DROP INDEX IF EXISTS schedule_deliveries_pending_idx;
ALTER TABLE schedule_deliveries DROP COLUMN IF EXISTS schedule_updated_at;

ALTER TABLE schedules
    DROP COLUMN IF EXISTS execution_actor_digest,
    DROP COLUMN IF EXISTS execution_actor;
