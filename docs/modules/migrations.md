# PostgreSQL migration history

| Version | Up migration |
| --- | --- |
| 1 | Initial schema (`migrations/000001_init_schema.up.sql`) creates workflows, composite-key tasks and checkpoints |
| 2 | Output schema (`migrations/000002_add_output_schema.up.sql`) adds task output validation metadata |
| 3 | Agents (`migrations/000003_create_agents_table.up.sql`) adds saved agent configurations |
| 4 | Artifacts (`migrations/000004_create_artifacts_table.up.sql`) uses a composite task foreign key |
| 5 | Provider and model (`migrations/000005_add_provider_model_to_tasks.up.sql`) adds task provider selection |
| 6 | Runtime task fields (`migrations/000006_add_runtime_task_fields.up.sql`) records retry, attempt and approval configuration |
| 7 | Events (`migrations/000007_create_event_logs.up.sql`) adds audit rows |
| 8 | Artifact repair (`migrations/000008_repair_artifact_task_reference.up.sql`) replaces legacy artifact constraints and validates ownership |
| 9 | Execution policies (`migrations/000009_execution_policies.up.sql`) persists failure policies |
| 10 | Durable runs (`migrations/000010_durable_executions.up.sql`) adds immutable execution definitions, task state, attempts, approvals, artifacts and checkpoints |
| 11 | Task execution options (`migrations/000011_task_execution_options.up.sql`) adds option and skip metadata |
| 12 | Audit cursor (`migrations/000012_audit_cursor.up.sql`) adds an event sequence and indexes for recovery |
| 13 | Listing indexes (`migrations/000013_listing_indexes.up.sql`) supports keyset workflow and queue projections |
| 14 | Token totals (`migrations/000014_model_token_totals.up.sql`) adds and backfills durable per-model usage rollups |

## Schema consequences

Every migration has a corresponding down file. Clean startup applies pending versions. Version 10 preserves legacy workflow/task rows and audit records and archives old artifacts where run identity is unavailable. Fresh bootstrap, upgrade from version 7 and verified dirty version 4 recovery are covered by integration tests. Follow the root recovery instructions before changing dirty migration state. [Recovery instructions](../operations.md#database-migration-recovery) · Integration tests (`internal/store/postgres_test.go`)
