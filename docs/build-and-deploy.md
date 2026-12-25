# Build and deployment

## Local development and build

Use Go 1.25.9 or later, Node.js 22.18 or later on the Node 22 line, and npm. Copy `.env.example` to `.env`. `make build-backend` produces `server` and `orch`, `make build-ui` runs `npm ci` and builds `ui/dist`, and `make run` builds and starts the bundled server. `make run-dev` starts the backend and Vite dev process. `make smoke` checks startup and probes. `Makefile` · [Project README](overview.md)

## Container deployment

The root image builds the UI with Node 22 and bundles the Go server and database migrations. The server runs as a non-root user and serves both the UI and API. The image includes Poppler, FFmpeg, Tesseract English data and DejaVu fonts. Its `HEALTHCHECK` probes `/api/v1/ready` (readiness). The standalone UI image builds with Node 22 and serves SPA routes through Nginx with `nosniff`/`DENY` headers, a `9m` body limit (matching the default 8 MiB file upload cap; raise `client_max_body_size` when increasing `MAX_FILE_BYTES`), and `/api` WebSocket proxy upgrades (`proxy_read_timeout 300s`). Root Dockerfile (`Dockerfile`) · UI Dockerfile (`ui/Dockerfile`) · Nginx configuration (`ui/nginx.conf`)

The Compose example runs PostgreSQL 17 and configures the orchestrator with `read_only: true`, `/tmp` tmpfs, `no-new-privileges:true`, disabled Compose editing and disabled memory fallback. Provide `POSTGRES_PASSWORD` via `.env` or secret management; set `POSTGRES_SSLMODE=verify-full` (or `require`) in production. Keep authentication and the browser on the same public origin and preserve `Host` and `X-Forwarded-Proto` at the reverse proxy. Compose example (`docker-compose.yaml.example`) · [Security](security.md)

## Supported enterprise modes and configuration

- **Self-hosted single workspace**: set `WORKSPACE_ID`, `DATABASE_URL`, `DEPLOYMENT_MODE=production`, `API_KEY` (at least 32 non-space characters), HTTPS `ALLOWED_ORIGIN`, and `VAULT_KEY` (base64-encoded 32 bytes kept outside the database).
- **Shared multi-workspace hosting**: set `WORKSPACES_JSON` with distinct HTTPS origin, owner key, PostgreSQL database/schema (separate restricted database role per workspace), and vault key per entry. Unknown hosts return `421`. Up to 100 workspaces per process.
- **External workers**: register typed workers via owner-only `POST /api/v1/workers` with explicit `allowedDestinations`, `maxOutputBytes` (default 64 KiB, max 1 MiB), and `maxTimeoutMs`. Deploy worker processes with `--read-only`, restricted egress, isolated scratch storage, no control-plane environment variables, and only the worker's `wrk-...` credential. Assignment results must include the current `leaseEpoch`.

## Offline sandbox worker

Run the optional `sandbox-worker` poller on a dedicated Linux VM as the account that owns a rootless Docker daemon. Rootless Docker needs systemd with cgroup v2 and delegated CPU, memory, and PID controls. Use the daemon's local Unix socket. The poller checks the daemon and runs a trusted canary before claiming assignments. Deploy the orchestrator API at an HTTPS origin the poller can reach. [Rootless Docker resource limits](https://docs.docker.com/engine/security/rootless/tips/#limiting-resources)

Build on the worker VM or preload the job image through your deployment process. Use the built image's content ID. The poller uses only that local image and never pulls images during assignment handling.

```bash
go build -o sandbox-worker ./cmd/sandbox-worker
worker_socket="${XDG_RUNTIME_DIR}/docker.sock"
docker --host "unix://$worker_socket" build -f Dockerfile.sandbox-worker -t llm-sandbox-job:local .
sandbox_image="$(docker --host "unix://$worker_socket" image inspect --format '{{.Id}}' llm-sandbox-job:local)"
./sandbox-worker --docker-socket "$worker_socket" --image-id "$sandbox_image" --check
```

As workspace owner, send the following JSON to `POST /api/v1/workers`. Save the returned `workerKey` in a regular owner-only file, then start the poller as that non-root user.

```json
{"id":"offline-worker","actionType":"sandbox.run","allowedDestinations":["offline.invalid"],"maxOutputBytes":65536,"maxTimeoutMs":12000}
```

```bash
./sandbox-worker --docker-socket "$worker_socket" --image-id "$sandbox_image" \
  --server https://orchestrator.example.com --worker-key-file /path/to/private/worker.key
```

Create a workflow with this task in its `tasks` array.

```json
{
  "id": "list-keys",
  "name": "sandbox.run",
  "input": {
    "workerId": "offline-worker",
    "kind": "script",
    "operation": "json.keys",
    "allowedHosts": ["offline.invalid"],
    "timeoutSeconds": 12,
    "input": {"region": "us", "priority": 2}
  }
}
```

The only operation is `json.keys`. It accepts a JSON object up to 32 KiB and returns sorted top-level keys after the orchestrator's input sanitization, excluding fields marked as redacted. The output appears as `result.keys` within the task output. `offline.invalid` is the required scope label for this worker. The job container has no outbound network, a read-only root filesystem, an 8 MiB scratch tmpfs, 64 MiB of memory with swap disabled, a quarter CPU and a 16-process cap. The poller serializes work and caps each job at ten seconds or the assignment deadline, whichever is earlier. The container receives the sanitized job object on stdin and runs the fixed image entrypoint.

The poller retries receipt submission with the same lease epoch. Revoke the worker using the owner API to stop future claims and submissions. The existing workflow effects flow handles uncertain outcomes. Each job enforces its deadline independently of the poller. After a forced poller crash, confirm any remaining `llm-sandbox-` containers have exited before removing them from the dedicated daemon. The orchestrator continues to report `executionMode: external_worker` because runtime enforcement belongs to the worker deployment.

## Migrations, upgrades and rollback

PostgreSQL migrations currently reach **version 46** (`000001`–`000046`). Back up the database and stop the old runtime before upgrading. Startup runs pending migrations inside the schema's pinned `search_path` before acquiring execution ownership. Each active executor is guarded by an advisory lock and monotonic `owner_epoch` row check (`000018`). Verify `schema_migrations` reports `dirty = false` after upgrade. On failed startup before activation, queued admissions remain durable. [Migration history](modules/migrations.md) · [Recovery instructions](operations.md#database-migration-recovery)

## Backups, restore and retention

- Run [the backup and restore drill](../scripts/backup-restore-drill.sh) with `SOURCE_DB_URL` and `TARGET_DB_URL`. Pause source writes and use an empty, disposable target database. The script restores a custom-format dump in one transaction, verifies `46:clean` in every migrated workspace schema, and compares per-schema table counts. `EXPECTED_MIGRATION_VERSION` selects the expected version for a historical drill.
- Back up `VAULT_KEY` (and per-workspace manifest keys) in a separate secret store. Database backups without the matching vault key cannot decrypt stored provider credentials.
- For production point-in-time recovery (PITR), enable PostgreSQL WAL archiving in your managed database or backup platform. Target RPO/RTO values must be configured and tested against your chosen hosting topology.
- File artifacts default to 30-day retention (max 366 days). Expired `file_versions` bytes are pruned per revision on startup and every 30 seconds by the supervisor. Voice sessions (`voice_sessions`, migration `000036`) enforce retention on reads/lists and are pruned on startup and periodically by the supervisor.

## Probes, SLOs and incident recovery

- **Liveness**: `GET /api/v1/health` (process alive). **Readiness**: `GET /api/v1/ready` (returns `503` if shutting down or PostgreSQL ping fails).
- **Observability & alerts**: scrape `GET /api/v1/metrics/export?format=prometheus` or poll `GET /api/v1/alerts` and `GET /api/v1/budget`. Monitor `provider_rate_spike`, `stuck_run`, `dropped_live_events`, `budget_exhausted`, `uncertain_actions`, and `unpriced_usage`.
- **Incident playbooks**:
  - *Forced restart*: previously `RUNNING` runs move to `INTERRUPTED` (completed tasks/artifacts preserved, pending approvals expired, pending `action_effects` marked `UNCERTAIN`, conclusively unused reservations released and claimed worker leases fenced). Eligible `QUEUED` runs start automatically after activation. Queued goals and legacy app runs with unverified ownership are interrupted.
  - *Uncertain side effects*: inspect `GET /api/v1/effects?status=UNCERTAIN` and resolve via approver/owner-only `POST /api/v1/effects/{key}/resolve` (`applied` or `not_applied`) before resuming.
  - *Dropped live events*: recover exact ordered history via `GET /api/v1/events?cursor=<seq>`.
  - *Stuck run*: supervisor cancels overdue tasks and records a `stuck_run` alert.
- `TestEnterpriseLoadDrill` checks local FIFO load and isolation across two workspace schemas. `TestDeploymentCrashAndRestore` force-terminates a disposable service with one running execution and one queued admission, restores both schemas into a fresh database, then checks interruption, approval expiry, queued execution, idempotency and isolation. Production load sizing, managed point-in-time recovery, high-availability failover and regional disaster recovery require deployment-specific testing. [Local drill commands](testing.md#commands-and-tools)

## CI and verification

The [CI workflow](../.github/workflows/ci.yml) runs the Go race suite on PostgreSQL 16 and 17, startup smoke, pinned lint and module checks, native media and production-image prerequisite checks, and a dedicated forced restart and restore drill. The Node 22 job runs UI lint, event tests, build and Chromium workflow smoke. [Deployment evaluation](r4-deployment-evaluation.md)
