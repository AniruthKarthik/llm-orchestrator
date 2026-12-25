# Operations and troubleshooting

## Choose a run mode

| Goal | Setup and action |
| --- | --- |
| Start locally | Copy `.env.example` to `.env` and run `make run`. Open the server at loopback port 8080. Empty DATABASE_URL uses memory |
| Run a file without the server | Build with `make build-backend`, set the relevant provider credential, then run `./orch examples/research_workflow.yaml` |
| Validate a definition offline | Use `./orch lint examples/branch_and_iteration.yaml`. Scaffold with `./orch scaffold -id example -name 'Example workflow'` |
| Inspect server history | Use `./orch trace -api http://127.0.0.1:8080/api/v1 RUN_ID` or replace trace with replay for a terminal run. Set API_KEY when the server requires it |
| Keep history across restarts | Configure DATABASE_URL, point MIGRATIONS_PATH to the migration directory and use one executor per schema |
| Run the development UI | Execute `make run-dev` or start the Go service and run Vite from `ui`. The proxy sends `/api` and WebSocket traffic to loopback port 8080 |

## Diagnose an issue

| Symptom | Check and interpretation |
| --- | --- |
| Process starts but LLM tasks fail | Check provider registration and saved task provider/model. Catalog errors may indicate unavailable discovery. A valid catalog alone does not prove generation permission |
| PostgreSQL server fails startup | Check the connection, migration path, ownership lock and migration version. Check `storageMode` if development memory fallback is enabled |
| A run disappeared after restart | Check the storage mode and schema. Memory history ends with the process. PostgreSQL retains interrupted runs and completed results |
| The user approved but execution is still waiting | Verify approval ID, workflow, task and active run. Check task deadlines. A duplicate or stale decision returns 409 |
| Run failed after some outputs completed | Read run detail, attempts and trace. Inspect prerequisite skips, rate-limit errors, deadlines and typed provider failures. Resume is explicit and can repeat unfinished work |
| Workflow edits appear blocked | An active reservation excludes replacement, deletion and duplicate execution. Use the active run detail to inspect or cancel it |
| Live updates stop | Check socket origin and session, readiness and the delivery drop count. An audit cursor page with more=true requires another request |
| Metrics show no costs | Configure both pricing rates for the exact provider/model key. Estimates use only reported usage. By-model token totals may exist even when cost estimates are unavailable |
| Browser shell loads but REST fails | Check Vite/Nginx routing, same-origin session, CSRF header for writes and forwarded host/scheme for TLS proxies |

## Database migration recovery

The server migrates a clean schema through version 46. Check the migration marker in each workspace schema. For a known dirty version 4 from the historical artifact foreign-key issue, stop the server, back up the database and verify both the dirty version marker and the absence of the artifacts table with a valid version 3 schema. With the same target database and migrations directory, run `migrate -path migrations -database "$DATABASE_URL" force 3`, then `migrate -path migrations -database "$DATABASE_URL" up`. For dirty version 8 after validation of legacy foreign keys, back up, verify the version 7 schema, reconcile mismatched artifact/workflow/task ownership, force version 7 and rerun migrations. Investigate other dirty states individually.

## Restart and restore checks

Use PostgreSQL run history to distinguish interrupted work from work accepted before the outage. Previously running executions are interrupted and require an explicit continuation. Eligible queued executions dispatch after startup. Compare a retried submission's run ID with the original admission by reusing its idempotency key.

For a backup verification drill, quiesce the source and use a newly created, disposable database as the target. Bring up the restored workspaces only after checking the migration versions and per-schema row counts. Keep the original source database separate while testing recovery. [Backup and restore instructions](build-and-deploy.md#backups-restore-and-retention)

## Scoped CI workflow trigger

Provision an administrator key plus a unique trigger key mapped to a workflow in WORKFLOW_TRIGGER_KEYS_JSON. First save a runnable definition as an administrator. Send a POST to its execute route using the scoped key and a stable Idempotency-Key for the logical CI job. Follow the status Location with the same scoped key until completed, failed, canceled or interrupted. Retried requests with the same key recover the admission. A new delivery uses a different key. The bundled `scripts/ci-workflow-pilot.py` can be invoked with `--url`, `--workflow`, `--other-workflow`, and `--delivery`, using `WORKFLOW_TRIGGER_KEY` from the environment. It checks scope, duplicate delivery and status polling.

[Configuration](configuration.md) · [Security](security.md) · [Build](build-and-deploy.md) · [API](api-reference.md)
