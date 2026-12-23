<div align="center">

# LLM Orchestrator

**Reliable, multi-provider AI workflow automation built for production teams.**

Design, govern, and run multi-step AI pipelines with durable checkpointing, human approvals, budget controls, and full auditability — without locking into a single model vendor.

[![CI](https://github.com/AniruthKarthik/llm-orchestrator/actions/workflows/ci.yml/badge.svg)](https://github.com/AniruthKarthik/llm-orchestrator/actions/workflows/ci.yml)
![Go 1.25.9+](https://img.shields.io/badge/Go-1.25.9+-00ADD8?logo=go&logoColor=white)
![React 19](https://img.shields.io/badge/React-19-61DAFB?logo=react&logoColor=black)
![PostgreSQL 16 & 17](https://img.shields.io/badge/PostgreSQL-16%20%7C%2017-4169E1?logo=postgresql&logoColor=white)
![License: MIT](https://img.shields.io/badge/License-MIT-green.svg)

[Why Teams Choose It](#why-teams-choose-it) · [Capabilities](#platform-capabilities) · [Quick Start](#quick-start) · [Enterprise Readiness](#enterprise-readiness) · [Documentation](#documentation)

</div>

---

## Executive Summary

Most AI prototypes break the moment they become business-critical: pipelines fail halfway through, retry steps silently repeat billable API calls, sensitive actions run without oversight, and teams get locked into one provider.

**LLM Orchestrator** is a self-hosted execution platform that turns declarative AI workflows into resilient, auditable dependency graphs (DAGs). It pairs a visual workflow builder, REST/WebSocket API, and CLI with durable PostgreSQL state (migrations `000001`–`000046`), multi-workspace isolation, role-based access control, and native support for cloud and local LLM providers (Groq, OpenAI, Anthropic, Gemini, OpenRouter via `OPENROUTER_API_KEY`, Ollama via `OLLAMA_BASE_URL`, and generic `LOCAL_LLM_URL` endpoints). See [agent infrastructure](docs/agent-infrastructure.md) and [external MCP servers](docs/mcp-servers.md) for the pluggable decision backend, MCP server registry/transports, LLM boss planner (`/goals`), hybrid vector + BM25 RAG, and configurable `MAX_FILE_BYTES`.

---

## Why Teams Choose It

| Business Challenge | How LLM Orchestrator Solves It |
| --- | --- |
| **Mid-run failures waste time and API spend** | Stage-level checkpointing and explicit run resume reuse completed outputs without re-running finished provider calls. |
| **Vendor lock-in & unpredictable model costs** | Native adapters for **OpenAI, Anthropic, Google Gemini, Groq**, and **local OpenAI-compatible** endpoints — with token, latency, estimated USD cost (`MODEL_PRICING_JSON`), and pre-dispatch budget enforcement. |
| **Unreviewed AI actions carry operational risk** | Built-in human-in-the-loop approval gates, attributable decisions, and an action-effects ledger ensure high-impact actions require explicit sign-off before executing. |
| **Governance & multi-team scale** | Multi-workspace schema isolation, RBAC/OIDC sessions, encrypted credential vaults, immutable run snapshots, and scoped CI triggers keep teams separated and compliant. |

---

## Platform Capabilities

### Orchestration & Automation
- **Visual DAG Execution** — Automatic topological planning, parallel stages, failure policies (`FAIL_FAST` / `CONTINUE_ON_FAILURE`), conditional branches (`when`), joins (`any` / `all`), and bounded sequential iteration (`for_each`).
- **Triggers & Scheduling** — Run on demand via UI/API/CLI, on cron or interval schedules, through verified event triggers, or via scoped CI credentials with idempotency keys.
- **Reusable Templates & Apps** — Package proven workflows into pinned templates and publish scoped, user-facing internal apps separated from operator consoles.
- **Context & Prompt Control** — JSON artifact handoffs, `{{TaskName.field}}` template interpolation, token-budgeted context assembly, and inline PNG/JPEG vision inputs.

### Multi-Agent & Provider Intelligence
- **Provider Flexibility** — Switch or route across Groq, OpenAI, Anthropic, Google Gemini, and self-hosted OpenAI-compatible endpoints (`LOCAL_LLM_URL`).
- **Goal-Driven Coordination** — Role-, capability-, and cost-aware routing with specialist discovery, handoffs, typed closed-set decisions, and domain memory.
- **Interoperability** — Versioned tool catalogs plus **MCP** and **A2A** support for integrating external agents and services.
- **Delegated execution** — `sandbox.run` dispatches to a registered external worker or calls a bounded HTTP fixture. The worker deployment supplies runtime isolation. [Execution contract](docs/runtime-contracts.md#sandbox-execution-boundary)

### Governance, Security & Reliability
- **Human-in-the-Loop Approvals** — Pause workflows for one-time, attributable approve/reject decisions in the UI, API, or CLI.
- **Multi-Tenant Isolation & Auth** — Per-workspace PostgreSQL isolation, optional API-key or OIDC/RBAC browser sessions with same-origin CSRF protection, and encrypted credential storage.
- **Resilient Execution** — Automatic retries, panic recovery, FIFO run queuing, advisory-lock execution fencing, and explicit continuation for interrupted runs after restarts.
- **Full Auditability** — Immutable per-run snapshots of workflow definitions, agent configs, task attempts, artifacts, approvals, and ordered event streams with cursor-based recovery.

### Enterprise Connectors, Knowledge & Media
- **Business Integrations** — Connectors for Google Workspace, messaging platforms, and IMAP/SMTP.
- **Scoped Knowledge Retrieval** — Versioned, ACL-aware corpus indexing with cited search results so derived outputs never widen source permissions.
- **Document & Multimodal Processing** — Built-in workers for spreadsheets, Markdown/PDF conversion and extraction, OCR, image handling, voice webhooks (with consent/handoff gates), and video processing (`ffmpeg`/`ffprobe`, `poppler`, `tesseract`).

---

## Representative Use Cases

| Use Case | Workflow Pattern |
| --- | --- |
| **Scheduled Executive Reporting** | Pull live data from Google Sheets → generate structured Markdown → convert to PDF on a recurring schedule. |
| **Approval-Gated Communications** | Draft customer or stakeholder updates → pause for operator review → dispatch via Slack/messaging only once approved. |
| **Internal Triage Apps** | Classify incoming requests into typed categories (`decision.classify`) behind a pinned template and publish a scoped app token with zero access to operator endpoints. |
| **CI-Integrated Automation** | Trigger approved workflows from GitHub Actions or internal pipelines using per-workflow `WORKFLOW_TRIGGER_KEYS_JSON` credentials and idempotent status polling. |

See [examples/](examples/) for runnable YAML definitions (including [research_workflow.yaml](examples/research_workflow.yaml) and [branch_and_iteration.yaml](examples/branch_and_iteration.yaml)) and [Benchmark Evidence](docs/m04-benchmark-evidence.md) for verified end-to-end scenarios.

---

## Quick Start

### Prerequisites
- **Go** `1.25.9+`
- **Node.js** `22.x` with `npm`
- **PostgreSQL** `16` or `17` *(optional for local trials — defaults to in-memory storage)*
- **LLM API key** *(required only when executing live LLM tasks; the UI and server start without one)*

### Run Locally in 3 Steps

```bash
git clone https://github.com/AniruthKarthik/llm-orchestrator.git
cd llm-orchestrator

cp .env.example .env
# Optional: add provider keys (e.g. OPENAI_API_KEY, ANTHROPIC_API_KEY, GEMINI_API_KEY, GROQ_API_KEY)
# Optional: set DATABASE_URL for persistent PostgreSQL storage

make run
```

Open **`http://localhost:8080`** to launch the visual workflow builder.

### Deployment Options

| Mode | Best For | Key Settings |
| --- | --- | --- |
| **Local / Eval (In-Memory)** | Fast demos, UI exploration, dry runs | Default when `DATABASE_URL` is unset |
| **Production (PostgreSQL)** | Durable history, multi-workspace isolation, restart recovery | `DATABASE_URL`, `API_KEY` (or OIDC), `SERVER_HOST`, `MODEL_PRICING_JSON` |
| **Containers & Compose** | Repeatable cloud or on-prem deployment with media workers | [Dockerfile](Dockerfile), [docker-compose.yaml.example](docker-compose.yaml.example) |

For production hardening, reverse-proxy TLS configuration, backups, health/readiness probes (`/api/v1/health`, `/api/v1/ready`), and migration recovery playbooks, see [Build & Deploy](docs/build-and-deploy.md) and [Operations](docs/operations.md).

---

## Interfaces at a Glance

### Visual Workflow Builder
Drag-and-drop DAG editor with live WebSocket execution tracking, node-level status, pending approval queues, run history, token/latency analytics (`p50`/`p95`), and per-run artifact inspection.

### REST & WebSocket API
Programmatic control over definitions, runs, approvals, events, metrics, and health:
- `POST /api/v1/workflows` & `PUT /api/v1/workflows/{id}` — Create and update definitions
- `POST /api/v1/workflows/{id}/execute` — Start a run (supports `Idempotency-Key`, returns `202` + `runId`)
- `GET /api/v1/executions` & `POST /api/v1/executions/{runId}/resume` — Inspect immutable history or resume unfinished work
- `GET /api/v1/approvals` & `POST /api/v1/workflows/{id}/tasks/{taskId}/approve|reject` — Manage human approval gates
- `GET /api/v1/events?cursor=latest` — Cursor-based audit feed and live-stream recovery
- `GET /api/v1/metrics`, `/api/v1/health`, `/api/v1/ready` — Telemetry, liveness, and database readiness

See the complete [API Reference](docs/api-reference.md) for pagination, error contracts, and scoped CI trigger usage.

### CLI (`orch`)
Headless execution, validation, scaffolding, tracing, and offline replay:

```bash
./orch examples/research_workflow.yaml                    # Execute a workflow YAML
./orch lint -json examples/branch_and_iteration.yaml      # Validate offline
./orch scaffold -id draft -name "Draft workflow" -o draft.yaml
./orch trace -api http://127.0.0.1:8080/api/v1 RUN_ID     # Inspect recorded events
./orch replay RUN_ID                                      # Export run bundle (zero provider calls)
```

---

## Enterprise Readiness

### Automated Verification (CI)
Every change on `master` is validated across six CI jobs:
- **Go race suite & PostgreSQL 16 integration** + startup smoke check
- **Go race suite & PostgreSQL 17 integration** + startup smoke check
- **Forced restart & multi-schema backup/restore drill** (custom-format `pg_dump` / `pg_restore` against PostgreSQL 16)
- **Media workers & production Docker image** (`pdftotext`, `pdftoppm`, `tesseract`, `ffprobe`, `ffmpeg`, non-root runtime check)
- **Go lint & module verification** (`golangci-lint`, `go mod tidy -diff`, `go mod verify`)
- **UI lint, unit tests, production build & Chromium browser smoke**

### Run Checks Locally

```bash
# Backend
make test          # Go race tests across ./cmd/... and ./internal/...
make smoke         # Startup, datastore selection, and health probe check
make test-media    # Strict PDF, OCR, and video tool tests (requires local binaries)

# Frontend
cd ui && npm ci && npm run lint && node --test tests/*.test.mjs && npm run build
npx playwright-core install chromium && npm run test:browser
```

Set `TEST_DB_URL` to a disposable PostgreSQL database to run schema integration tests locally. See [Testing](docs/testing.md) for details.

### Evaluation Boundaries
To help technical buyers plan production rollouts transparently:
- Third-party SaaS integrations (Google Workspace OAuth, Slack, Discord, WhatsApp Business, IMAP/SMTP, telephony webhooks, and paid media/STT/TTS billing) are validated in CI against contract fixtures rather than live vendor accounts.
- Production acceptance requires validating live credentials, TLS/OIDC setup, load targets, and disaster-recovery procedures in your target environment. See [Deployment Evaluation](docs/r4-deployment-evaluation.md) and [Scope of Evidence](docs/testing.md#scope-of-evidence).

---

## Documentation

| Guide | What It Covers |
| --- | --- |
| [Documentation Index](docs/README.md) | Complete knowledge base and module guides |
| [Architecture](docs/architecture.md) | System layers, runtime boundaries, and extension points |
| [API Reference](docs/api-reference.md) | REST endpoints, pagination cursors, WebSockets, and errors |
| [Build & Deploy](docs/build-and-deploy.md) | Deployment modes, PostgreSQL migrations (`000001`–`000042`), backups, and probes |
| [Operations](docs/operations.md) | Runbooks, troubleshooting, migration recovery, and scoped CI triggers |
| [Security](docs/security.md) | Authentication, browser sessions, CSRF protection, and credential isolation |
| [Testing](docs/testing.md) | Verification suites, commands, and evidence limits |
| [Benchmark Evidence](docs/m04-benchmark-evidence.md) | Multi-tenant benchmark workflows and enterprise failure matrix |
| [Deployment Evaluation](docs/r4-deployment-evaluation.md) | Remaining live-environment production acceptance criteria |
| [Roadmap](FUTURE_FEAT.md) | Implemented foundations and proposed future capabilities |

---

## License

Licensed under the [MIT License](LICENSE).
