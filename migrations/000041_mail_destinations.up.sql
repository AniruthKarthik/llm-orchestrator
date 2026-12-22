-- Legacy mailbox grants never recorded their authorized server.
ALTER TABLE connector_grants ADD COLUMN IF NOT EXISTS mail_destinations JSONB;
