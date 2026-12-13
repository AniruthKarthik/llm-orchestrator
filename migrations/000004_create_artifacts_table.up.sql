CREATE TABLE artifacts (
    id TEXT PRIMARY KEY,
    workflow_id TEXT NOT NULL REFERENCES workflows(id),
    task_id TEXT NOT NULL,
    name TEXT NOT NULL,
    type TEXT NOT NULL,
    data JSONB,
    metadata JSONB,
    created_at TIMESTAMP WITH TIME ZONE NOT NULL,
    CONSTRAINT artifacts_task_workflow_fkey FOREIGN KEY (task_id, workflow_id) REFERENCES tasks(id, workflow_id)
);
