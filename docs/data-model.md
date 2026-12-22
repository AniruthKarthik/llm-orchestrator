# Data model and persistence

## Runtime entities

| Entity | Identity and semantics |
| --- | --- |
| Workflow | Editable graph with workflow ID, timeout and failure policy, plus a projection of the current execution |
| Task | Workflow-scoped ID, dependencies, input and output, schema, retry and approval options, and state including cancellation or skip reason |
| Run | Separate run ID, workflow ID, optional parent, immutable definition and agent snapshot, status and timestamps |
| Attempt | Run and task identity plus attempt number. Iterated tasks record item index and item attempt where applicable |
| Approval | Run and task identity plus unique decision ID, current decision state and timestamps |
| Artifact | Unique artifact ID linked to workflow, run and task. Stage views index previous outputs by workflow and run |
| Checkpoint | Run identity in its record and version, workflow identity, definition signature and stage in its current progress payload |
| Audit event | Stable event ID, optional run/task identity, timestamp, payload and stored sequence for global recovery |
| MCP server | Workspace-scoped external MCP server definition (`http`, `streamable_http`, `sse`, `stdio`), allowlists, vault credential ID, side-effect defaults, and content revision (`000043_mcp_servers`) |
| Knowledge chunk | Indexed document slice with token count and optional dense embedding (`real[]`, optional `pgvector` extension via `000044_pgvector_knowledge`) |
| Goal plan snapshot | Persisted planner source (`llm` or `capability`), validated DAG `planSteps` (`stepId`, `dependsOn`, `requiresApproval`), selections, and budget bounds |

Domain types (`internal/core`) · Storage records (`internal/store/models.go`) · Run contracts (`internal/store/runs.go`)

## Serialization and lifecycle

REST writes accept timeout milliseconds. Stored Go records carry `time.Duration` values, encoded as nanoseconds in record JSON. Task and workflow conversions copy mutable input, output, schema, options and timestamp or policy pointers. PostgreSQL uses JSONB for stored state and handles legacy nullable fields. Shared codecs surface invalid input and corrupt stored data. Record conversions (`internal/store/store.go`) · JSON codecs (`internal/store/json_fields.go`)

Start persists a queued run and immutable definition before responding. Terminal task completion commits its artifact with task state. Explicit continuation has a new run ID and carries completed outputs forward. Draft edits, reruns and deletion do not rewrite earlier run definitions. Run preparation (`internal/executor/runs.go`) · [Storage](modules/storage.md)

## In-memory and PostgreSQL semantics

Memory uses synchronized maps and copies records at storage boundaries. PostgreSQL adds migration-backed durability, transactional state transitions and an execution owner lock per schema. Legacy artifacts without run identity remain available through the legacy query. Current run checkpoints reference persisted progress rather than embedding all task output values. [Migrations](modules/migrations.md)
