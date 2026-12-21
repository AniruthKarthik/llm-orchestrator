ALTER TABLE usage_reservations
    ADD COLUMN retain_on_failure BOOLEAN NOT NULL DEFAULT false;
