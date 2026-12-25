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
| 15 | Workspace binding (`migrations/000015_workspace.up.sql`) binds each schema to one `workspace_id` |
| 16 | Workspace members (`migrations/000016_workspace_members.up.sql`) adds `workspace_members` for built-in, service, and SSO identities |
| 17 | Credentials (`migrations/000017_credentials.up.sql`) adds encrypted vault `credentials` |
| 18 | Execution owner (`migrations/000018_execution_owner.up.sql`) adds monotonic `owner_epoch` fencing on `workspace_binding` |
| 19 | Files (`migrations/000019_files.up.sql`) adds versioned binary `files` and `file_versions` |
| 20 | Side effects (`migrations/000020_side_effects.up.sql`) adds `action_effects` and approval status index |
| 21 | Budgets (`migrations/000021_budgets.up.sql`) adds `workspace_budget` and `usage_reservations` |
| 22 | External workers (`migrations/000022_external_workers.up.sql`) adds `external_workers` and `worker_assignments` |
| 23 | Versioned catalog (`migrations/000023_versioned_catalog.up.sql`) adds `skill_versions`, `skill_heads`, `agent_versions`, and `agent_heads` |
| 24 | Governed tools (`migrations/000024_tools.up.sql`) adds declarative `tool_actions` |
| 25 | Coordination (`migrations/000025_coordination.up.sql`) adds `coordination_handoffs` |
| 26 | Model connections (`migrations/000026_model_connections.up.sql`) adds `model_connections` |
| 27 | Connectors (`migrations/000027_connectors.up.sql`) adds `connector_grants` |
| 28 | Channel identities (`migrations/000028_channel_identities.up.sql`) adds `channel_identities` and `channel_deliveries` |
| 29 | Domain memory (`migrations/000029_domain_memory.up.sql`) adds `domain_memories` |
| 30 | Schedules (`migrations/000030_schedules.up.sql`) adds `schedules` and `schedule_deliveries` |
| 31 | Event triggers (`migrations/000031_event_triggers.up.sql`) adds `event_triggers` and `trigger_deliveries` |
| 32 | Knowledge (`migrations/000032_knowledge.up.sql`) adds `knowledge_documents` and `knowledge_chunks` |
| 33 | Templates (`migrations/000033_templates.up.sql`) adds `template_versions`, `template_heads`, and `template_instances` |
| 34 | Published apps (`migrations/000034_published_apps.up.sql`) adds `published_apps`, `app_releases`, and `app_runs` |
| 35 | Reservation retention (`migrations/000035_reservation_retain_on_failure.up.sql`) adds `retain_on_failure` on `usage_reservations` |
| 36 | Voice sessions (`migrations/000036_voice_sessions.up.sql`) adds `voice_sessions` with retention and member indexes |
| 37 | Event trigger enrollment (`migrations/000037_event_trigger_enrollment.up.sql`) adds the authenticated execution identity. Existing rows require an authenticated save before admitting new deliveries. |
| 38 | Schedule enrollment (`migrations/000038_schedule_enrollment.up.sql`) records the authenticated execution identity and marks deliveries that can be reconciled from a durable run. |
| 39 | App release bindings (`migrations/000039_app_release_bindings.up.sql`) pins app connector identities. It enrolls existing releases backed by published connection-free templates. Other legacy releases require republishing. |
| 40 | Tool action revisions (`migrations/000040_tool_action_revision.up.sql`) assigns immutable revisions. Pre-existing tool credentials require an authenticated save against the reviewed current registration. |
| 41 | Mail destinations (`migrations/000041_mail_destinations.up.sql`) adds approved endpoints for IMAP and SMTP credentials. Older grants require owner re-enrollment. |
| 42 | Knowledge provenance (`migrations/000042_knowledge_provenance.up.sql`) records lineage for derived knowledge. Legacy publications without provenance remain visible for administration and require re-indexing to return to retrieval. |
| 43 | MCP servers (`migrations/000043_mcp_servers.up.sql`) adds the persistent external MCP server registry table. |
| 44 | pgvector knowledge (`migrations/000044_pgvector_knowledge.up.sql`) attempts best-effort `CREATE EXTENSION IF NOT EXISTS vector` and adds `knowledge_chunks.embedding real[]` (safe on plain PostgreSQL). |
| 45 | File size cap (`migrations/000045_files_max_bytes.up.sql`) drops the hardcoded 8 MiB `CHECK` constraint on `file_versions.data` so `MAX_FILE_BYTES` applies consistently. |
| 46 | Knowledge vector index (`migrations/000046_knowledge_vector_index.up.sql`) adds conditional cosine HNSW indexes for `384`, `768`, `1024`, and `1536` dimensions when `pgvector` is available, preserving existing `real[]` arrays. |

## Schema consequences

Every migration has a corresponding down file. Clean startup applies pending versions `000001`–`000046`. Version 10 preserves legacy workflow/task rows and audit records and archives old artifacts where run identity is unavailable. Version 15 binds populated legacy schemas to `default`. Integration tests cover fresh bootstrap, upgrade from version 7, dirty version 4 recovery, and individual enrollment migrations. The deployment drill verifies a multi-schema backup and restore at version 46. The [December 21 evidence](../m04-benchmark-evidence.md) records the earlier PostgreSQL 17 version 36 drill. Follow the root recovery instructions before changing dirty migration state. [Recovery instructions](../operations.md#database-migration-recovery) · Integration tests (`internal/store/postgres_test.go`)
