#!/usr/bin/env bash
set -euo pipefail

port=${SERVER_SMOKE_PORT:-18080}
log=$(mktemp)
pid=

cleanup() {
    if [[ -n "$pid" ]]; then
        kill "$pid" 2>/dev/null || true
        wait "$pid" 2>/dev/null || true
    fi
    rm -f "$log"
}
trap cleanup EXIT

check_memory_startup() {
    local database_url=$1 fallback=$2 body
    DATABASE_URL="$database_url" ALLOW_MEMORY_FALLBACK="$fallback" API_KEY= WORKFLOW_TRIGGER_KEYS_JSON= \
        SERVER_PORT=":$port" ./server >"$log" 2>&1 &
    pid=$!
    for ((attempt = 0; attempt < 50; attempt++)); do
        if ! kill -0 "$pid" 2>/dev/null; then
            cat "$log" >&2
            return 1
        fi
        if body=$(curl -fsS --max-time 1 "http://127.0.0.1:$port/api/v1/ready" 2>/dev/null); then
            [[ "$body" == *'"storageMode":"memory"'* ]]
            curl -fsS --max-time 1 "http://127.0.0.1:$port/api/v1/health"
            kill "$pid"
            wait "$pid"
            pid=
            return
        fi
        sleep 0.1
    done
    cat "$log" >&2
    return 1
}

unreachable_database='postgres://orchestrator@127.0.0.1:1/orchestrator?sslmode=disable&connect_timeout=2'
if DATABASE_URL="$unreachable_database" ALLOW_MEMORY_FALLBACK=false WORKFLOW_TRIGGER_KEYS_JSON= \
    SERVER_PORT=":$port" timeout 10s ./server >"$log" 2>&1; then
    printf '%s\n' 'Expected configured PostgreSQL startup to fail' >&2
    exit 1
fi
grep -q 'initialize configured PostgreSQL store' "$log"

if DATABASE_URL= API_KEY= WORKFLOW_TRIGGER_KEYS_JSON='{"build":"smoke-test-credential-value-0000"}' \
    SERVER_PORT=":$port" timeout 10s ./server >"$log" 2>&1; then
    printf '%s\n' 'Expected scoped trigger configuration without API_KEY to fail' >&2
    exit 1
fi
grep -q 'API_KEY is required when configuring workflow trigger credentials' "$log"

check_memory_startup '' false
check_memory_startup "$unreachable_database" true
