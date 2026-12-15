# Directory map

| Path | Role |
| --- | --- |
| `cmd/orch`, `cmd/server`, `cmd/testgroq` | Local CLI, service, and provider diagnostic |
| `internal/core`, `internal/dag`, `internal/dsl` | Model, validation, deterministic planning and definition loaders |
| `internal/executor` | Admission, run preparation, lifecycle, approval, retries, middleware and workers |
| `internal/agents`, `internal/providers`, `internal/httpclient` | Prompt assembly, provider contracts/adapters, and HTTP transport |
| `internal/api` | REST routes and resources, sessions, scoped triggers, WebSockets and health |
| `internal/store`, `migrations` | Record conversion, memory/PostgreSQL engines, history, indexes and schema versions 1–14 |
| `internal/events`, `internal/observer` | Event fan-out, audit logs, metrics and run analytics |
| `internal/config`, `internal/secrets`, `internal/plugin` | Environment, provider credentials, and local extension hooks |
| `ui/src` | Browser app, shared state, client, hooks, components and pages |
| `ui/tests` | Node-based browser data and event handling tests |
| `.github/workflows`, `scripts` | CI, startup smoke and scoped workflow pilot |
| `examples`, `docs` | Runnable/scaffold examples and deployment evaluation |
| Root build and config files | Go and npm manifests, container builds, Compose example, Make and dotenv template |
| `mds` | Self-contained knowledge base, coverage map and reusable generation prompt |

[Change impact and source ownership](change-impact.md)
