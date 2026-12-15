# Operation map

Use this map to answer a question that does not appear in the FAQ. Start with the operation or state named in the question, then combine its entry-point row with the referenced call trace and contract. Every row identifies an observable handoff. Following a function name into source is optional.

## How to assemble an answer

1. **Choose the entry and mode.** Identify the actor and entry point, whether the request uses a browser session, administrator key or CI key, and whether state is in memory or PostgreSQL.
2. **Keep identifiers separate.** Workflow IDs identify editable definitions. Run IDs identify immutable execution snapshots. Task IDs are scoped to the workflow or run. Approval IDs identify one pending decision. Cursors belong to their respective feeds.
3. **Follow ownership transitions.** Walk from the trigger to its receiver, validation, reservation or read, state owner, durable write or external call, and what the caller can observe. Determine whether an acknowledgment means accepted, written, or terminal.
4. **Apply conditions in order.** Explain which branch is selected, what happens on failure, whether retry is safe, and what appears in history or the UI. Read neighboring operations when the question spans cancellation, resume, or another later action.
5. **Separate facts from reconstruction.** State which transitions are documented and which depend on deployment, live provider output or missing evidence. Use source paths as navigation aids when a request needs exact source-level detail.

## REST, WebSocket and server-owned entry points

API paths in this table are relative to `/api/v1`. A browser route with the same spelling is a separate entry point.

| Method and resource | Owner and terminal observation | Where to trace |
| --- | --- | --- |
| GET `/health` | Serve current process status and selected store mode. The response does not establish storage readiness | [Startup and shutdown](execution-flows.md#server-startup-and-shutdown) |
| GET `/ready` | Check the configured backend before reporting ready. PostgreSQL ping failure gives 503 | [Operations](operations.md#diagnose-an-issue) |
| GET `/session` | Report whether cookie/auth configuration identifies a valid session and return its CSRF token | [Browser login and expiry](security.md#browser-login-and-expiry) |
| POST `/session` | Validate origin and administrator key, issue a signed browser cookie and CSRF token | [Browser login and expiry](security.md#browser-login-and-expiry) |
| GET `/meta/providers` | Discover or read cached per-provider model lists with one shared refresh per provider | [Providers](modules/providers.md#one-provider-call-and-its-failure-paths) |
| GET `/config/compose` | Read the local Compose document or fall back to the example | [Compose editing path](security.md#compose-editing-path) |
| PUT `/config/compose` | Validate and atomically replace the on-disk file | [Compose editing path](security.md#compose-editing-path) |
| GET `/workflows` | Select current workflow summaries, with optional search and keyset paging | [Pagination and compatibility cases](api-reference.md#pagination-and-compatibility-cases) |
| POST `/workflows` | Validate and atomically write a new definition, tasks and generated agents | [Create, edit, inspect, or delete](execution-flows.md#create-edit-inspect-or-delete-a-workflow) |
| GET `/workflows/{id}` | Return the editable definition plus task projection | [Create, edit, inspect, or delete](execution-flows.md#create-edit-inspect-or-delete-a-workflow) |
| GET `/workflows/{id}/plan` | Reconstruct current records and plan deterministic topology without executing it | [Create, edit, inspect, or delete](execution-flows.md#create-edit-inspect-or-delete-a-workflow) |
| GET `/workflows/{id}/events` | Read recent audit records for the workflow, regardless of which run now owns it | [Sequence and cursor recovery](modules/storage.md#sequence-and-cursor-recovery) |
| PUT `/workflows/{id}` | Reserve the workflow and replace the editable definition and its current projections | [Transaction and ownership rules](modules/storage.md#transaction-and-ownership-rules) |
| DELETE `/workflows/{id}` | Remove the current definition and projections while retaining run-owned history | [Authoritative records](modules/storage.md#authoritative-records-and-projections) |
| POST `/workflows/{id}/execute` | Resolve idempotency, reserve the workflow, persist a queued snapshot, and return the run ID | [Start, admit, and execute a run](execution-flows.md#start-admit-and-execute-a-run) |
| POST `/workflows/{id}/tasks/{taskID}/approve` | Consume a valid pending decision and signal the executor wait | [Approval, cancellation, and resume](execution-flows.md#approval-cancellation-and-resume) |
| POST `/workflows/{id}/tasks/{taskID}/reject` | Record a rejection and fail the waiting task under its configured policy | [Approval, cancellation, and resume](execution-flows.md#approval-cancellation-and-resume) |
| GET `/approvals` | List current local pending decisions whose contexts are still active | [Approval, cancellation, and resume](execution-flows.md#approval-cancellation-and-resume) |
| GET `/agents` | Combine saved agents and registry-only entries, preferring saved records for matching IDs | [Agent module](modules/agents.md#registry-and-execution) |
| GET `/artifacts` | Choose current projections, one run's artifacts or the legacy archive, then filter by optional scoped task ID | [Artifact retrieval](api-reference.md#artifact-retrieval) |
| GET `/queues` | Read current pending, running and waiting tasks. Paged views use lighter projections | [Pagination and compatibility cases](api-reference.md#pagination-and-compatibility-cases) |
| GET `/metrics` | Read grouped counts, catalog cache, persisted usage and live delivery drops | [How usage becomes metrics](modules/services-observability.md#how-usage-becomes-metrics-and-a-run-trace) |
| GET `/events` | Read recent audit or recover the global event feed by durable sequence | [Sequence and cursor recovery](modules/storage.md#sequence-and-cursor-recovery) |
| GET `/executions` | Page historical run summaries by creation time and ID, with optional workflow scope | [Pagination and compatibility cases](api-reference.md#pagination-and-compatibility-cases) |
| GET `/executions/{runID}` | Read the immutable definition snapshot and current run-owned state in one detail response | [Authoritative records](modules/storage.md#authoritative-records-and-projections) |
| GET `/executions/{runID}/status` | Return ID, workflow and status while checking scoped trigger visibility | [Request decisions](security.md#how-requests-are-admitted) |
| GET `/executions/{runID}/events` | Read recent events of one run | [API reference](api-reference.md#endpoint-catalog) |
| GET `/executions/{runID}/trace` | Read initial execution and analytics, then a paginated recorded timeline | [How usage becomes metrics](modules/services-observability.md#how-usage-becomes-metrics-and-a-run-trace) |
| POST `/executions/{runID}/cancel` | Verify that the requested run is active and signal its exact reservation | [Approval, cancellation, and resume](execution-flows.md#approval-cancellation-and-resume) |
| POST `/executions/{runID}/resume` | Validate parent/checkpoint, copy completed work and admit a new run | [Approval, cancellation, and resume](execution-flows.md#approval-cancellation-and-resume) |
| GET `/ws` | Authorize upgrade, set heartbeat and queue, stream live delivery until disconnect or shutdown | [Browser state](modules/frontend-foundation.md#which-page-reads-which-state) |
| OPTIONS preflight | Return CORS method and header information before API authentication | [Request decisions](security.md#how-requests-are-admitted) |
| Unknown `/api/` path | After applicable auth, return an API 404 rather than serving the SPA | [API middleware](api-reference.md#which-handler-is-called) |
| Browser page/asset | Serve a file from the built UI when present. Otherwise fall back to its index for client routes | [Frontend build](modules/frontend-config.md) |

## Browser, CLI, internal and deployment entrances

| Entry | First owner and continuation | Follow-up |
| --- | --- | --- |
| Browser `/` | Dashboard reads shared metrics and workflow/agent summaries | [Frontend](modules/frontend-foundation.md#which-page-reads-which-state) |
| Browser `/workflows` | Workflow list reads the current projection, and provides actions and builder links | [Workflow operations](execution-flows.md#create-edit-inspect-or-delete-a-workflow) |
| Browser `/workflows/new` and `/workflows/:id` | Builder edits a local graph, serializes it and separately reads the current plan and artifacts for a saved ID | [Builder](modules/workflow-builder.md) |
| Browser `/executions` | Monitor reads audit, approvals and selected run detail. Local URL query parameters select run/workflow history | [Browser state](modules/frontend-foundation.md#which-page-reads-which-state) |
| Browser `/queues` | Queue projection with paging, polling and task-triggered refresh | [Browser state](modules/frontend-foundation.md#which-page-reads-which-state) |
| Browser `/agents`, `/providers`, `/artifacts`, `/config` | Agent and model views, artifact explorer and compose access | [Frontend pages](modules/frontend-pages.md) · [Artifact retrieval](api-reference.md#artifact-retrieval) · [Compose editing path](security.md#compose-editing-path) |
| `orch workflow.yaml` or JSON | Local parse/compile, shared executor and memory store; prompt or auto-approve current decisions | [CLI entry and recorded replay](execution-flows.md#cli-entry-and-recorded-replay) |
| `orch lint` and `orch scaffold` | Offline planning validation and starter file generation | [Commands](modules/commands.md) |
| `orch trace` and `orch replay` | Read the history API with event cursors | [CLI inspection](modules/commands.md#inspect-a-run-through-the-cli) |
| `cmd/testgroq` | Dedicated Groq diagnostic using configured local credentials | [Commands](modules/commands.md#groq-diagnostic) |
| Stage worker and task hooks | Runtime gates → handler resolution → middleware and observer hooks → attempts → atomic completion | [Inside one task](execution-flows.md#what-runs-inside-one-task) · [Embedding boundaries](modules/executor-primitives.md#embedding-boundaries) |
| Provider request and catalog refresh | Model generation records usage; catalog discovery independently supplies model lists | [Provider generation](modules/providers.md#one-provider-call-and-its-failure-paths) · [Catalog behavior](modules/providers.md#catalog-refresh-and-failure) |
| Supervisor tick | Query overdue running task deadlines and cancel only the matching execution | [Supervisor path](modules/executor-primitives.md#supervisor-path) |
| Startup, signal shutdown, interrupted-run reconciliation | Initialize storage and owner, recover run state, start services, then drain on shutdown | [Startup and shutdown](execution-flows.md#server-startup-and-shutdown) |
| Build, install, migration and CI | Build server/UI, apply schema operations, or run the scoped trigger pilot | [Build and deployment](build-and-deploy.md) · [Operations](operations.md) |
| Change to a cross-layer feature | Compare the owning component, stored contract, consumers and tests | [Change impact](change-impact.md) |

## What counts as an answer

For a handle/trace question, give the entry point and ordered decisions, identify the persisted result and its observer, and describe the branch relevant to the question. For a behavior question, give the exact condition, scope and mode, then the outcome. For a change question, identify the owner and affected interfaces or persisted data before choosing tests. Cite the linked guides supporting the answer. If a question depends on an unverified deployment or asks for an omitted source detail, identify the evidence needed to resolve that part.
