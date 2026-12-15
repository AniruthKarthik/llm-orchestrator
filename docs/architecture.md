# Verified architecture

## System shape

The server and CLI assemble the same executor and provider contracts. The HTTP service adds sessions, REST resources, an optional PostgreSQL backend, and application-owned shutdown. The browser reads and changes definitions through REST, receives live events over WebSocket, and reconciles audit history through a cursor. [Commands](modules/commands.md) · [API module](modules/api.md)

```mermaid
flowchart LR
  UI[React UI] -->|REST and session| API[HTTP API]
  CLI[orch CLI] --> DSL[YAML or JSON compiler]
  API --> EXEC[Executor and admission]
  DSL --> EXEC
  EXEC --> DAG[Deterministic stage planner]
  EXEC --> WORKER[In-process workers]
  EXEC --> AGENT[Agent prompt executor]
  AGENT --> PROVIDER[Provider adapters]
  EXEC --> STORE[Memory or PostgreSQL]
  API -->|reads and cursors| STORE
  EXEC --> BUS[Bounded event bus]
  BUS -->|WebSocket live delivery| UI
```

## Boundaries

- A workflow is the current editable definition. Each admitted run snapshots the definition and its agents, owns its task states and attempts, and records outputs by run identity. Scheduler and projection guards protect active work. [Data model](data-model.md)
- A validated DAG yields sorted stages. Gates check successful prerequisites and branch semantics. Bounded workers perform attempts, subject to a global concurrency limit. Approvals and retry delays release attempt permits. [Executor](modules/executor.md)
- Storage receives caller contexts and owns record snapshots. PostgreSQL commits run transitions and audit rows together. The in-memory implementation applies equivalent transitions under its lock. [Storage](modules/storage.md)
- The event bus and WebSocket carry bounded live delivery. The execution monitor backfills durable events after reconnect or overflow and deduplicates by event ID. [Observability](modules/services-observability.md)

## State and extension boundaries

`executor.Worker` is the in-process work contract. `providers.Provider` is the common LLM interface. Execution context exposes local tools and memory to embedded integrations. The standard agent path assembles requests from task input and run artifacts. [Executor primitives](modules/executor-primitives.md) · [Providers](modules/providers.md)

## Evidence limits

The supported server model uses one executor owner per PostgreSQL schema. Startup marks unfinished runs interrupted. Multiple active executors, remote workers, retrieval, and chat integrations remain evaluation topics. [Deployment evaluation](operations.md#scoped-ci-workflow-trigger)
