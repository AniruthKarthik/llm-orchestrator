# Persistence module

## Records and contracts

`Store` exposes context-aware definition, workflow, task, artifact, event, metrics and listing operations and embeds `RunStore`. Record conversions preserve workflow and run identity, task options, failure policies and mutable snapshots. JSON-compatible payloads and pointer fields are isolated at memory storage boundaries. PostgreSQL's codecs report encode/decode errors and support nullable legacy columns. Interfaces and mappings (`internal/store/store.go`) · Models (`internal/store/models.go`) · JSON codecs (`internal/store/json_fields.go`)

## In-memory backend

Memory stores workflows, projections, checkpoints and events alongside run-owned task records, attempts, approvals and artifacts. Its mutex provides atomic definition and execution transitions. When a current workflow is deleted, previous run history remains available for the process lifetime. Memory operations (`internal/store/memory.go`) · Memory run operations (`internal/store/memory_runs.go`)

## PostgreSQL backend

PostgreSQL runs numbered migrations, connects via pgxpool, and pings during startup and readiness checks. Transactional execution writes keep terminal tasks and artifacts together and persist audit entries with state changes. A commit-ordered event sequence supports recovery and a token rollup avoids scanning all audit rows on metrics polls. SQL pages return workflow and queue projections instead of full task payloads. PostgreSQL store (`internal/store/postgres.go`) · Transactional writes (`internal/store/postgres_execution.go`) · Run persistence (`internal/store/postgres_runs.go`) · Listing (`internal/store/listing.go`)

## Tests

Memory tests cover snapshots, validation and basic operations. PostgreSQL tests cover bootstrap and recovery, transactional rollback, durable run reconciliation, query plans, cursor paging and blocked reads. Set `TEST_DB_URL` for the PostgreSQL cases. Storage tests (`internal/store`) · [Testing](../testing.md)

## Authoritative records and projections

| PostgreSQL relation | Identity and contents | Why a reader uses it |
| --- | --- | --- |
| `workflows` | Workflow ID, name, description, status, timeout and failure policy, timestamps, optional owning run ID | Current definition and status, readiness of the workflow for editing, workflow listing |
| `tasks` | Composite ID `(id, workflow_id)`, definition fields, current runtime state and options | Load the editable graph and current task results, count tasks, and build the dashboard queue |
| `agents` | Agent ID, prompt, provider/model, role, tools and configuration | Resolve generated or saved agents when capturing a run definition |
| `execution_runs` | Run ID, workflow ID, optional parent ID constrained to that workflow, immutable definition JSON, projected flag, status, timestamps and error | Run history, idempotent acceptance lookup, replay, restart reconciliation and continuation |
| `execution_tasks` | `(run_id, task_id)`, JSON state | One task state per run, independent of the workflow projection |
| `execution_attempts` | `(run_id, task_id, attempt)`, JSON state and optional iteration/item-attempt fields inside the record | Observe per-attempt errors and terminal outcomes without overwriting the final task result |
| `execution_artifacts` | `(run_id, id)`, references the run/task pair, JSON output record | Load run-owned results and copy completed output to continuations |
| `execution_approvals` | Approval ID, run/task foreign key, JSON decision state and decided time | Verify approval ownership and inspect past decisions |
| `execution_checkpoints` | `(run_id, id)`, bytes and creation time | Read latest versioned progress to validate continuation |
| `artifacts`, `checkpoints` | Workflow projection records, with artifact ownership tied to task/workflow pair | Current UI result and legacy projection paths |
| `legacy_execution_artifacts` | Artifact ID, workflow ID and JSON record with historical ownership | Archive read for artifacts without assigned run identity |
| `event_logs` | Event ID, sequence, type, workflow/run/task scope, timestamp, severity, message and payload | Transactional audit, recent event arrays, cursor recovery and run traces |
| `model_token_totals` | Model key and prompt/completion/total counters | Cumulative recorded usage in global metrics without scanning event history |

The run table does not depend on the current workflow row. Deleting a workflow definition drops the current projection and clears legacy non-run audit data for that workflow. Its run records, attempts, artifacts, approvals and run-linked audit remain available. Run detail reads its saved definition and per-run children in one repeatable-read PostgreSQL transaction.

## Transaction and ownership rules

| Operation | Checks and writes | Behavior on conflict or interruption |
| --- | --- | --- |
| `SaveDefinition` | Validate record set, create or update workflow, write generated agents and replace tasks in one transaction. Replace clears current artifact/checkpoint projections | Duplicate create is a conflict. A failed transaction leaves the original definition and projections intact |
| `CreateRun` | Validate snapshot, task and artifact identities, insert `QUEUED` run, tasks and any inherited artifacts | A repeated ID cannot create a second run. HTTP can look up the accepted ID after a conflicting admission |
| `StartRun` | Move only `QUEUED` to `RUNNING` for matching run/workflow. Write start event. For projected runs replace workflow/task projections and populate inherited artifacts | An unprojected historical continuation starts normally but does not replace the current workflow |
| `UpdateTask` / `CompleteTask` | Require matching active run and task. PostgreSQL takes a shared lock on the run while writing task and attempt state plus qualifying audit. Completion also inserts the artifact in the same transaction. Only the run owning the current workflow can update the projections | A late write from another run cannot alter the current projection. Completion failure rolls back the task and artifact write together |
| `SaveApproval` / `DecideRunApproval` | Persist waiting task, decision record and waiting audit together. A decision can change one still-pending approval for the matching running execution | Repeated, expired or wrong-run decisions return conflict. An approved decision and the task's return to running are separate steps |
| `FinishRun` / `InterruptRuns` | Terminalize the active run, cancel unfinished tasks/attempts where applicable, expire pending approvals, and record a run event. Update the visible workflow only when it points to this run | Terminal runs cannot be overwritten by a retry of finalization. Restart interrupts prior running executions. The executor separately recovers eligible queued runs from their saved definitions |

The memory implementations perform the corresponding state changes under their mutex and return copied records. The owner lock in PostgreSQL is session-scoped on a dedicated connection. It differs from the transaction-level lock used by event writers. Closing the owner connection releases ownership. A second owner is rejected before restart reconciliation.

## Sequence and cursor recovery

- `saveEvent` uses a PostgreSQL transaction-level advisory lock before allocating the sequence. This serializes sequence allocation with commit so a client advancing a cursor cannot miss a lower sequence that commits later. In memory the event sequence advances under the store mutex.
- Event ID is the deduplication identity. PostgreSQL ignores reinsertions with the same ID, and memory tracks IDs. Duplicate usage events do not increment token totals again. The token rollup update is in the same write as the event insert.
- `ReadEventPage` reads one snapshot of the global maximum sequence and the selected event rows. A cursor below the current maximum reads matching records in ascending sequence, starting strictly after it. With more than a page remaining, the next cursor is the last emitted sequence. Otherwise it advances to the global high-water mark, even if a workflow filter produced zero rows.
- `cursor=latest` returns the latest page in ascending order and the current high-water mark. A cursor above that mark returns a latest page with `reset`. An empty event array can therefore carry a meaningful cursor.
- A trace for one run instead uses `(timestamp, id)` ordering. Its input cursor is the ID of a previously returned event in that run. Run history pagination uses newest-first `(created_at, id)` ordering and accepts the existing ID of the last run as `before`.

## Where to make changes

Change both backend implementations when behavior belongs to the store contract. Workflow edits touch record conversion, definition writes and task projection reads. Run lifecycle changes additionally touch active-run checks, state/audit transaction ordering, run snapshots, and startup reconciliation. A new event can affect both durable ordering and browser display. Use the storage tests for rollback, legacy schema, concurrent state and cursor behavior, plus API tests for outward status and response contracts.
