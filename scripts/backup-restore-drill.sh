#!/usr/bin/env bash
set -euo pipefail

# Verifies a backup of all migrated workspace schemas in one database.
# Usage:
#   SOURCE_DB_URL=postgres://... TARGET_DB_URL=postgres://... ./scripts/backup-restore-drill.sh
# Quiesce the source and provide an empty, disposable target database.
# Requires pg_dump, pg_restore, and psql on PATH.

: "${SOURCE_DB_URL:?SOURCE_DB_URL is required}"
: "${TARGET_DB_URL:?TARGET_DB_URL is required}"

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
dump_file="$tmp/orchestrator.dump"
expected_version="${EXPECTED_MIGRATION_VERSION:-45}"

query() {
    local dsn=$1
    shift
    psql -X -w --dbname="$dsn" -At -v ON_ERROR_STOP=1 "$@"
}

check_migrations() {
    local dsn=$1 label=$2 versions
    versions=$(query "$dsn" -v "version=$expected_version" <<'SQL'
SELECT format('SELECT count(*) = 1 AND bool_and(version = %L::bigint AND NOT dirty) FROM %I.schema_migrations',
              :'version', schemaname)
FROM pg_catalog.pg_tables
WHERE tablename = 'schema_migrations'
\gexec
SQL
)
    if [[ -z "$versions" ]] || grep -qv '^t$' <<< "$versions"; then
        echo "$label must have migrated workspace schemas, each at version ${expected_version}:clean" >&2
        exit 1
    fi
}

snapshot_counts() {
    query "$1" <<'SQL'
SELECT format('SELECT json_build_array(%L, %L, count(*)) FROM %I.%I',
              schemaname, tablename, schemaname, tablename)
FROM pg_catalog.pg_tables AS tables
WHERE EXISTS (
    SELECT FROM pg_catalog.pg_tables AS migrations
    WHERE migrations.schemaname = tables.schemaname
      AND migrations.tablename = 'schema_migrations'
)
ORDER BY schemaname COLLATE "C", tablename COLLATE "C"
\gexec
SQL
}

check_migrations "$SOURCE_DB_URL" Source
target_empty=$(query "$TARGET_DB_URL" -c "
    SELECT NOT EXISTS (
        SELECT FROM pg_catalog.pg_namespace
        WHERE nspname NOT IN ('public', 'information_schema') AND nspname !~ '^pg_'
    ) AND NOT EXISTS (
        SELECT FROM pg_catalog.pg_class WHERE relnamespace = 'public'::regnamespace
    );")
if [[ "$target_empty" != t ]]; then
    echo "Restore target must be an empty, disposable database" >&2
    exit 1
fi

echo "Backing up source database..."
snapshot_counts "$SOURCE_DB_URL" > "$tmp/source-counts.jsonl"
pg_dump -w --format=custom --no-owner --no-privileges --file="$dump_file" --dbname="$SOURCE_DB_URL"
test -s "$dump_file"

echo "Restoring into target database..."
pg_restore -w --single-transaction --exit-on-error --no-owner --no-privileges --dbname="$TARGET_DB_URL" "$dump_file"

echo "Checking clean migration versions and per-schema table counts..."
check_migrations "$TARGET_DB_URL" Target
snapshot_counts "$TARGET_DB_URL" > "$tmp/target-counts.jsonl"
diff -u "$tmp/source-counts.jsonl" "$tmp/target-counts.jsonl"
echo "Backup/restore drill succeeded."
