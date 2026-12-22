# Design decisions evidenced by implementation

| Decision | Effect and trade-off |
| --- | --- |
| Keep an editable workflow separate from immutable runs | Edits, deletion and reruns do not alter previous run definitions. Projected records and run records serve different views |
| Persist admission before HTTP 202 | Clients receive a real run identity and can use the same idempotency key after a timeout |
| Use stage frontiers and bounded workers | Independent tasks in a stage run concurrently with deterministic planning. Stage boundaries also define artifact visibility |
| Require explicit continuation after interruption | Operators can review repeated provider calls or side effects before resuming unfinished work |
| Commit transitions before live delivery | Durable history survives subscriber lag. Browser clients need a separate cursor and deduplication |
| Use an application-owned session for the browser | An HttpOnly cookie keeps the shared key out of browser build variables. Cookie writes need CSRF checks |
| Support one executor owner per PostgreSQL schema | Startup acquires an advisory lock and advances the persisted ownership generation. Fenced writes reject stale owners |
| Keep schedule admission and cursor settlement durable | Unrelated workflows can run concurrently within the workspace cap. Each schedule advances cadence and its cursor under one owner |
| Keep authorization evidence with persisted effects and derived data | Legacy grants without approved destinations require re-enrollment. Knowledge publications without provenance require re-indexing before retrieval |
| Bound prompt preparation by model and stage | Prompt text and images fit a conservative estimated window. Truncation can omit context |

[Architecture](architecture.md) · [Failure and recovery behavior](execution-flows.md) · [Evidence limits](testing.md#scope-of-evidence)
