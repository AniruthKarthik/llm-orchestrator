ALTER TABLE event_logs ADD COLUMN sequence bigint GENERATED ALWAYS AS IDENTITY;
CREATE UNIQUE INDEX event_logs_sequence_idx ON event_logs (sequence);
CREATE INDEX event_logs_workflow_sequence_idx ON event_logs (workflow_id, sequence);
