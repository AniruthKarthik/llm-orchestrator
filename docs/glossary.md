# Glossary

| Term | Meaning |
| --- | --- |
| Workflow | Editable task graph and current execution projection |
| Run | A separately identified execution of a saved workflow definition |
| Projection | Current workflow/task records used by the dashboard, builder and queue |
| Reservation | Executor guard that serializes work admission and definition mutation for one workflow |
| Parent run | The earlier run used as the basis for an explicit continuation |
| DAG | Directed acyclic task dependency graph |
| Stage | Group of dependency-ready tasks that can run concurrently |
| Attempt | One numbered execution try for a task or an iteration item |
| Approval ID | Unique token for a currently pending run/task decision |
| Artifact | Stored task output linked to a workflow, run and task |
| Checkpoint | Versioned progress marker that can be checked against a saved definition |
| Interruption | Startup reconciliation of a previously queued or running execution |
| Event cursor | Persisted audit position used for REST backfill |
| Provider catalog | Cached list of model identifiers returned by configured providers |
| Idempotency key | Caller key that identifies a repeat of the same start or resume operation |
| Scoped trigger key | Credential permitted to start one configured workflow and poll its run status |

[Data model](data-model.md) · [Execution flows](execution-flows.md)
