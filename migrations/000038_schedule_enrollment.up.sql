ALTER TABLE schedules
    ADD COLUMN IF NOT EXISTS execution_actor TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS execution_actor_digest TEXT NOT NULL DEFAULT '';

ALTER TABLE schedule_deliveries ADD COLUMN IF NOT EXISTS schedule_updated_at TIMESTAMPTZ;
CREATE INDEX IF NOT EXISTS schedule_deliveries_pending_idx ON schedule_deliveries (scheduled_for)
    WHERE status = 'TRIGGERED' AND schedule_updated_at IS NOT NULL;
