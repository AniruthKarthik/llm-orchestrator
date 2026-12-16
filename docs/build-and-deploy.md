# Build and deployment

## Local development and build

Use Go 1.25.9 or later, Node.js 22.18 or later on the Node 22 line, and npm. Copy `.env.example` to `.env`. `make build-backend` produces `server` and `orch`, `make build-ui` runs `npm ci` and builds `ui/dist`, and `make run` builds and starts the bundled server. `make run-dev` starts the backend and Vite dev process. `make smoke` checks startup and probes. `Makefile` · [Project README](overview.md)

## Container deployment

The root image builds the UI with Node 22 and the Go server binary, then serves the UI and API from the Go process. The standalone UI image builds with Node 22 and serves SPA routes through Nginx. Its `/api` proxy forwards WebSocket upgrades to `orchestrator:8080`. Use the appropriate Docker build context so each `.dockerignore` excludes host dependencies and build outputs. Root Dockerfile (`Dockerfile`) · UI Dockerfile (`ui/Dockerfile`) · Nginx configuration (`ui/nginx.conf`)

The Compose example includes PostgreSQL and configures the orchestrator for a container listener. Keep authentication and the browser on the same public origin. Preserve the host and forwarded HTTPS scheme when terminating TLS at a reverse proxy. Compose example (`docker-compose.yaml.example`) · [Security](security.md)

## CI and operations

The GitHub Actions workflow runs Go race tests and smoke checks using PostgreSQL 16 and a separate Node 22 job for UI lint, event tests, production build and a Chromium smoke test. The opt-in CI workflow trigger accepts a scoped credential and idempotency key. The supplied pilot polls status until completion or a deadline. CI workflow (`.github/workflows/ci.yml`) · [Deployment evaluation](operations.md#scoped-ci-workflow-trigger)

PostgreSQL migrations currently reach version 14. Use one server executor per schema. Configured database failures halt startup unless memory fallback is explicitly enabled. The linked recovery instructions cover verified dirty version 4 and version 8 failures. [Migration history](modules/migrations.md) · [Recovery instructions](operations.md#database-migration-recovery)
