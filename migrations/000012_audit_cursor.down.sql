DROP INDEX event_logs_workflow_sequence_idx;
DROP INDEX event_logs_sequence_idx;
ALTER TABLE event_logs DROP COLUMN sequence;
