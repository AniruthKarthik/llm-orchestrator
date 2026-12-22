# Verified architecture

## System shape

The server and CLI assemble the same executor and provider contracts. Self-hosted mode opens a workspace runtime. Shared hosting selects an independent runtime by configured host, with its own store, executor, vault and event bus. The HTTP service adds member roles, built-in sessions, optional OIDC, REST resources and application-owned shutdown. The browser reads and changes definitions through REST, receives live events over WebSocket, and reconciles audit history through a cursor. [Deployment](build-and-deploy.md) · [Commands](modules/commands.md) · [API module](modules/api.md)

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
- A workflow run snapshots each agent's resolved skill version. Provider credentials are resolved from the task override, the selected agent's configured scope, or the selected model connection according to the execution path. Snapshots store credential references.
- A validated DAG yields sorted stages. Gates check successful prerequisites and branch semantics. Bounded workers perform attempts, subject to a global concurrency limit. Approvals and retry delays release attempt permits. [Executor](modules/executor.md)
- Storage receives caller contexts and owns record snapshots. PostgreSQL commits run transitions and audit rows together. The in-memory implementation applies equivalent transitions under its lock. [Storage](modules/storage.md)
- Typed file handles select an immutable workspace revision. Each revision has its own expiry and integrity digest. A shorter expiry on the head version does not shorten older revisions. Revoking the file ID blocks every revision.
- Multimodal and media workers handle images (`image.generate` and file-backed vision), speech (`audio.transcribe`, `audio.synthesize`), documents/spreadsheets/OCR (`document.extract`, `document.convert`, `document.ocr`), and video (`video.process`) via F05 file handles, vault-scoped model connections, workspace budget reservations (`RetainOnFailure: true`), and isolated scratch subprocesses (`pdftotext`, `pdftoppm`, `tesseract`, `ffprobe`, `ffmpeg`). Voice sessions (`voice_sessions`, migration 36) enforce signed webhooks, caller identity mapping, consent gating, retention pruning, bounded goals, and safe human handoff.
- The workspace running quota is enforced when a durable run leaves `QUEUED`. Standalone runs, goal parents and specialist child runs each occupy a slot while `RUNNING`. A quota denial ends the accepted run before any task starts. [Runtime contracts](runtime-contracts.md#identity-ordering-and-writes)
- The event bus and WebSocket carry bounded live delivery. The execution monitor backfills durable events after reconnect or overflow and deduplicates by event ID. [Observability](modules/services-observability.md)

## State and extension boundaries

`executor.Worker` is the in-process work contract. `providers.Provider` is the common LLM interface. Execution context exposes local tools and memory to embedded integrations. The standard agent path assembles requests from task input and run artifacts. [Executor primitives](modules/executor-primitives.md) · [Providers](modules/providers.md)

## Evidence limits

Each PostgreSQL schema has one execution owner and a generation check on execution writes. Startup recovers durably queued work and interrupts work claimed by the prior runtime. External worker claims use the registration's action type, destination grant and deadline. Deployment supplies process isolation. Knowledge search uses the admitted member and current role. Published app downloads require a handle in filtered output and file provenance from the same run. The repository has connector, scheduling, interoperability, retrieval and app paths with fixture coverage and open production acceptance gaps. [Verification scope](testing.md#scope-of-evidence)
