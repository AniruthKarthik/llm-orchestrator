# Project overview

## Purpose and capabilities

LLM Orchestrator runs dependency graphs from a React workflow builder, a REST API, or the `orch` CLI. It plans deterministic stages, executes independent tasks concurrently, and routes tasks to an in-process worker or an agent backed by OpenAI, Anthropic, Gemini, or Groq. Definitions can express failure policies, approval gates, conditional branches, joins, bounded iteration, prompt budgets, and inline image inputs. [Project README](../README.md)

The execution monitor shows run history, approvals, attempts, artifacts, provider usage and latency. PostgreSQL preserves immutable run definitions and results across restarts. Memory mode provides the same run model for one process lifetime. On startup, previously running executions become `INTERRUPTED` and eligible queued workflows launch from their saved definitions. Explicit continuation of an interrupted run reuses completed work under a new run ID. [Architecture](architecture.md) · [Execution flows](execution-flows.md)

## Technology and entry points

| Entry point | Role |
| --- | --- |
| `cmd/server` (`cmd/server/main.go`) | Go HTTP service, optional PostgreSQL, provider setup, supervisor, and static UI when built |
| `cmd/orch` (`cmd/orch/main.go`) | Local YAML/JSON execution in memory. The command package also provides offline lint and scaffold plus API-backed trace and replay |
| `cmd/testgroq` (`cmd/testgroq/main.go`) | Standalone Groq diagnostic |
| `ui/src/main.tsx` | React and TypeScript browser entry served by Vite, Go, or standalone Nginx |

## Build, run and test commands

Use Go 1.25.9 or later and Node.js 22.18 or later on the Node 22 line. `make run` builds the backend and UI. `make test` runs the Go race suite and `make smoke` checks startup. Configure `TEST_DB_URL` to add disposable PostgreSQL integration tests. [Build and deployment](build-and-deploy.md) · [Testing](testing.md)

## Configuration and deployment

The server binds to loopback and uses memory storage by default. Configure `DATABASE_URL` for PostgreSQL and a provider key for LLM tasks. Optional administrator API authentication supports browser sessions and scoped workflow triggers for CI. The Compose example and both container builds are checked in. [Configuration](configuration.md) · [Security](security.md)

## Evidence

The earlier architecture snapshot at `18c17dd` passed Go race tests on PostgreSQL 16, startup smoke, UI lint and tests, and a production build. The current verification guide records PostgreSQL 16 and 17 checks, the forced restart and restore drill, and local Chromium and provider fixtures. Production acceptance depends on the deployment environment. [Verification](testing.md) · [Evidence limits](testing.md#scope-of-evidence)
