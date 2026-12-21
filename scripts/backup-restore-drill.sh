#!/usr/bin/env bash
set -euo pipefail

# Verifies backup/restore of a migrated orchestrator PostgreSQL database.
# Usage:
#   SOURCE_DB_URL=postgres://... TARGET_DB_URL=postgres://... ./scripts/backup-restore-drill.sh
# Requires pg_dump, pg_restore, and psql on PATH.

: "${SOURCE_DB_URL:?SOURCE_DB_URL is required}"
: "${TARGET_DB_URL:?TARGET_DB_URL is required}"

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

dump_file="$tmp/orchestrator.dump"
expected_version="${EXPECTED_MIGRATION_VERSION:-36}"

echo "Backing up source database..."
pg_dump --format=custom --no-owner --no-privileges --file="$dump_file" "$SOURCE_DB_URL"
test -s "$dump_file"

echo "Restoring into target database..."
pg_restore --clean --if-exists --no-owner --no-privileges --dbname="$TARGET_DB_URL" "$dump_file"

echo "Checking schema migration version and row counts..."
version_line=$(psql "$TARGET_DB_URL" -Atc "SELECT version || ':' || CASE WHEN dirty THEN 'dirty' ELSE 'clean' END FROM schema_migrations;")
if [[ "$version_line" != "${expected_version}:clean" ]]; then
    echo "Unexpected restored migration state: $version_line (expected ${expected_version}:clean)" >&2
    exit 1
fi

for table in workspace_binding workflows execution_runs execution_approvals action_effects files file_versions workspace_budget external_workers worker_assignments skill_versions skill_heads agent_versions agent_heads tool_actions coordination_handoffs model_connections connector_grants channel_identities channel_deliveries domain_memories schedules schedule_deliveries event_triggers trigger_deliveries knowledge_documents knowledge_chunks template_versions template_heads template_instances published_apps app_releases app_runs voice_sessions; do
    src_count=$(psql "$SOURCE_DB_URL" -Atc "SELECT count(*) FROM $table;")
    dst_count=$(psql "$TARGET_DB_URL" -Atc "SELECT count(*) FROM $table;")
    if [[ "$src_count" != "$dst_count" ]]; then
        echo "Row count mismatch for $table: source=$src_count target=$dst_count" >&2
        exit 1
    fi
    echo "  $table: $dst_count rows verified"
done

echo "Backup/restore drill succeeded."
