-- Bind all tables in this schema together, including historical run snapshots.
CREATE TABLE workspace_binding (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    workspace_id text NOT NULL CHECK (workspace_id ~ '^[a-z][a-z0-9_-]{0,62}$')
);

-- A populated legacy schema always belongs to the compatibility workspace.
INSERT INTO workspace_binding (workspace_id)
SELECT 'default' WHERE EXISTS (SELECT FROM workflows)
    OR EXISTS (SELECT FROM agents)
    OR EXISTS (SELECT FROM event_logs)
    OR EXISTS (SELECT FROM execution_runs)
    OR EXISTS (SELECT FROM legacy_execution_artifacts)
    OR EXISTS (SELECT FROM model_token_totals);
