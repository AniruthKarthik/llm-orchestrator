CREATE INDEX tasks_queue_page_idx ON tasks (status COLLATE "C", workflow_id COLLATE "C", id COLLATE "C")
    WHERE status IN ('PENDING', 'RUNNING', 'WAITING_FOR_APPROVAL');
CREATE INDEX workflows_page_idx ON workflows (id COLLATE "C");
