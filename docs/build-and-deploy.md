# Build and deployment

## Local development and build

Use Go 1.25.9 or later, Node.js 22.18 or later on the Node 22 line, and npm. Copy `.env.example` to `.env`. `make build-backend` produces `server` and `orch`, `make build-ui` runs `npm ci` and builds `ui/dist`, and `make run` builds and starts the bundled server. `make run-dev` starts the backend and Vite dev process. `make smoke` checks startup and probes. `Makefile` · [Project README](overview.md)

## Container deployment

The root image builds the UI with Node 22 and the Go server binary, runs as a non-root user, includes database migrations, and serves the UI and API from the Go process. Its `HEALTHCHECK` probes `/api/v1/ready` (readiness). The standalone UI image builds with Node 22 and serves SPA routes through Nginx with `nosniff`/`DENY` headers, a `9m` body limit (matching the 8 MiB file upload cap), and `/api` WebSocket proxy upgrades (`proxy_read_timeout 300s`). Root Dockerfile (`Dockerfile`) · UI Dockerfile (`ui/Dockerfile`) · Nginx configuration (`ui/nginx.conf`)

The Compose example runs PostgreSQL 17 and configures the orchestrator with `read_only: true`, `/tmp` tmpfs, `no-new-privileges:true`, disabled Compose editing and disabled memory fallback. Provide `POSTGRES_PASSWORD` via `.env` or secret management; set `POSTGRES_SSLMODE=verify-full` (or `require`) in production. Keep authentication and the browser on the same public origin and preserve `Host` and `X-Forwarded-Proto` at the reverse proxy. Compose example (`docker-compose.yaml.example`) · [Security](security.md)

## Supported enterprise modes and configuration

- **Self-hosted single workspace**: set `WORKSPACE_ID`, `DATABASE_URL`, `DEPLOYMENT_MODE=production`, `API_KEY` (at least 32 non-space characters), HTTPS `ALLOWED_ORIGIN`, and `VAULT_KEY` (base64-encoded 32 bytes kept outside the database).
- **Shared multi-workspace hosting**: set `WORKSPACES_JSON` with distinct HTTPS origin, owner key, PostgreSQL database/schema (separate restricted database role per workspace), and vault key per entry. Unknown hosts return `421`. Up to 100 workspaces per process.
- **External workers**: register typed workers via owner-only `POST /api/v1/workers` with explicit `allowedDestinations`, `maxOutputBytes` (default 64 KiB, max 1 MiB), and `maxTimeoutMs`. Deploy worker processes with `--read-only`, restricted egress, isolated scratch storage, no control-plane environment variables, and only the single-use `wrk-...` key.

## Migrations, upgrades and rollback

PostgreSQL migrations currently reach **version 36** (`000001`–`000036`). Back up the database and stop the old runtime before upgrading. Startup runs pending migrations inside the schema's pinned `search_path` before acquiring execution ownership. Each active executor is guarded by an advisory lock and monotonic `owner_epoch` row check (`000018`). Verify `schema_migrations` reports `dirty = false` after upgrade. On failed startup before activation, queued admissions remain durable. [Migration history](modules/migrations.md) · [Recovery instructions](operations.md#database-migration-recovery)

## Backups, restore and retention

- Run [scripts/backup-restore-drill.sh](../scripts/backup-restore-drill.sh) with `SOURCE_DB_URL` and `TARGET_DB_URL` to perform and verify custom-format `pg_dump`/`pg_restore` backups, migration version `36:clean`, and per-table row counts across all 34 checked tables (`workspace_binding`, `workflows`, `execution_runs`, `execution_approvals`, `action_effects`, `files`, `file_versions`, `workspace_budget`, `external_workers`, `worker_assignments`, `skill_versions`, `skill_heads`, `agent_versions`, `agent_heads`, `tool_actions`, `coordination_handoffs`, `model_connections`, `connector_grants`, `channel_identities`, `channel_deliveries`, `domain_memories`, `schedules`, `schedule_deliveries`, `event_triggers`, `trigger_deliveries`, `knowledge_documents`, `knowledge_chunks`, `template_versions`, `template_heads`, `template_instances`, `published_apps`, `app_releases`, `app_runs`, and `voice_sessions`). Migration `000035` adds `retain_on_failure` on `usage_reservations`.
- The restore drill writes to the target with clean restore enabled and checks one search path. Use a disposable target database and verify each workspace schema independently when testing shared deployments. Source writes should be paused for the count comparison.
- Back up `VAULT_KEY` (and per-workspace manifest keys) in a separate secret store. Database backups without the matching vault key cannot decrypt stored provider credentials.
- For production point-in-time recovery (PITR), enable PostgreSQL WAL archiving in your managed database or backup platform. Target RPO/RTO values must be configured and tested against your chosen hosting topology.
- File artifacts default to 30-day retention (max 366 days). Expired `file_versions` bytes are pruned per revision on startup and every 30 seconds by the supervisor. Voice sessions (`voice_sessions`, migration `000036`) enforce retention on reads/lists and are pruned on startup and periodically by the supervisor.

## Probes, SLOs and incident recovery

- **Liveness**: `GET /api/v1/health` (process alive). **Readiness**: `GET /api/v1/ready` (returns `503` if shutting down or PostgreSQL ping fails).
- **Observability & alerts**: scrape `GET /api/v1/metrics/export?format=prometheus` or poll `GET /api/v1/alerts` and `GET /api/v1/budget`. Monitor `provider_rate_spike`, `stuck_run`, `dropped_live_events`, `budget_exhausted`, `uncertain_actions`, and `unpriced_usage`.
- **Incident playbooks**:
  - *Forced restart*: previously `RUNNING` runs move to `INTERRUPTED` (completed tasks/artifacts preserved, pending approvals expired, pending `action_effects` marked `UNCERTAIN`, reserved budgets released, claimed worker leases fenced); unclaimed `QUEUED` runs resume automatically once ready.
  - *Uncertain side effects*: inspect `GET /api/v1/effects?status=UNCERTAIN` and resolve via approver/owner-only `POST /api/v1/effects/{key}/resolve` (`applied` or `not_applied`) before resuming.
  - *Dropped live events*: recover exact ordered history via `GET /api/v1/events?cursor=<seq>`.
  - *Stuck run*: supervisor cancels overdue tasks and records a `stuck_run` alert.
- **Verified baseline drills**: `TestEnterpriseLoadAndRestartDrill` runs concurrent multi-workspace FIFO load (2 workspaces, identical workflow/task IDs, real PostgreSQL 17 schemas, file creation), verifies zero cross-workspace exposure and p95 latency well under the 5 s local SLO, then checks seeded interruption and recovery states through a runtime restart, verifying `INTERRUPTED` + `QUEUED` recovery. On 2026-12-21, a disposable PostgreSQL 17 (`postgres:17-alpine`) run passed the full Go race suite (`migrations 000001`–`000036`) and custom-format `pg_dump`/`pg_restore` drill (`36:clean`, all 34 checked tables matched row counts). Production load sizing, real `SIGKILL` interruption drills, multi-schema restores, external PITR/HA failover, and multi-region DR remain release checks tracked in [todo.md](../todo.md).

## CI and verification

The GitHub Actions workflow runs Go race tests and smoke checks using PostgreSQL and a separate Node 22 job for UI lint, event tests, production build and a Chromium smoke test. CI workflow (`.github/workflows/ci.yml`) · [Deployment evaluation](operations.md#scoped-ci-workflow-trigger)
