BEGIN;

DO $$
DECLARE
    legacy_constraint name;
BEGIN
    FOR legacy_constraint IN
        SELECT conname
        FROM pg_constraint
        WHERE conrelid = 'artifacts'::regclass
          AND confrelid = 'tasks'::regclass
          AND contype = 'f'
          AND conkey = ARRAY[
              (SELECT attnum FROM pg_attribute WHERE attrelid = 'artifacts'::regclass AND attname = 'task_id')
          ]
    LOOP
        EXECUTE format('ALTER TABLE artifacts DROP CONSTRAINT %I', legacy_constraint);
    END LOOP;
END $$;

ALTER TABLE artifacts DROP CONSTRAINT IF EXISTS artifacts_task_workflow_fkey;
ALTER TABLE artifacts ADD CONSTRAINT artifacts_task_workflow_fkey
    FOREIGN KEY (task_id, workflow_id) REFERENCES tasks(id, workflow_id);

COMMIT;
