# LLM Orchestrator

Built for teams running multi-step AI work whose pipelines fail midway, repeat paid provider calls, or lock them into a single vendor. Stage-level checkpointing and explicit run resume reuse completed task outputs without repeating completed provider calls on restart or continuation, while human-in-the-loop approval gates let operators review or intervene before continuing. Native support for four providers (Groq, OpenAI, Anthropic, and Google Gemini) avoids vendor lock-in, and real-time token usage plus configurable cost telemetry (`MODEL_PRICING_JSON`) track spend across runs.

LLM Orchestrator is a local-first execution engine designed to transform declarative workflow definitions into robust, dynamic execution graphs (DAGs) for AI agents.

It prioritizes reliability, modularity, and intelligence, handling complex task dependencies, multi-agent coordination, and resilient state persistence.

[Click here for the Demo video](https://www.youtube.com/watch?v=nfE9GLoMmCg)
---

## Key Features

- **Dynamic DAG Execution:** Automatically manages task dependencies and parallel execution stages using topological sorting.
- **Multi-Agent Coordination:** Role-based routing with capability-aware and cost-aware logic.
- **Advanced Context Management:** 
    - **JSON Artifact Injection:** Automatically passes data between tasks in clean JSON format.
    - **Template Interpolation:** Reference previous task outputs using `{{TaskName.field}}`.
    - **Context Stitching:** Intelligently manages context window limits with token-aware truncation.
- **Human-in-the-Loop:** Pause execution for manual approval or intervention via REST/UI.
- **Resiliency:** Automatic retries, panic recovery, and stage-level checkpointing.
- **Real-time Observability:** Event-driven architecture with WebSockets for live UI updates and token usage tracking.
- **Pluggable Providers:** Native support for Groq, OpenAI, Anthropic, Gemini, and local OpenAI-compatible endpoints (`LOCAL_LLM_URL`) with policy-driven routing.
- **Enterprise Runtime:** Multi-workspace isolation (`000015`–`000042`), RBAC/OIDC sessions, encrypted vault credentials, `owner_epoch` execution fencing, versioned binary file handles, attributable approvals and `action_effects` ledger, concurrent budgets, leased external worker assignments, versioned catalog/tools, MCP/A2A interoperability, goal-driven coordination, typed decisions, Google Workspace/messaging/IMAP-SMTP connectors, domain memory, cron/interval schedules, verified event triggers, scoped knowledge retrieval, reusable templates, published user-facing apps, and multimodal/voice/document/video workers. See the [verification guide](docs/testing.md) and [deployment guide](docs/build-and-deploy.md).
- **Persistence:** Repository pattern with support for in-memory and PostgreSQL storage with integration coverage on versions 16 and 17 (migrations `000001`–`000042`).

---

## Architecture at a Glance

The system is composed of several decoupled layers:

1.  **Core Domain:** Defines the `Workflow`, `Task`, and `Artifact` primitives.
2.  **DAG Engine:** Validates graphs and computes the optimal topological execution order.
3.  **Executor:** Manages the lifecycle of workflow runs, handling concurrency, retries, and middleware.
4.  **Agent Layer:** Handles prompt engineering, context injection, and agent-specific execution logic.
5.  **Provider Layer:** Unified interface for interacting with various LLM APIs.
6.  **Persistence Layer:** Abstracts state management across different storage engines.
7.  **API & UI:** Provides a RESTful interface and a reactive React-based workflow builder.

The architecture guide traces the workflow from definition through persistence and the browser. [Architecture guide](docs/architecture.md)

---

## Getting Started

### Prerequisites
- **Go:** 1.25.9+
- **Node.js:** 22.x with npm (CI and Docker use Node 22; [ui/package.json](ui/package.json) does not declare an `engines` field).
- **PostgreSQL:** (Optional) For persistent storage.
- **API keys:** Configure a provider key to run LLM tasks. The server can start and serve the UI without one.

### Installation

1.  **Clone and Enter:**
    ```bash
    git clone https://github.com/AniruthKarthik/llm-orchestrator.git
    cd llm-orchestrator
    ```

2.  **Configuration:**
    ```bash
    cp .env.example .env
    # Add provider keys when you are ready to execute LLM tasks
    ```

3.  **Build and Run:**
    ```bash
    make run    # Builds the UI, server and CLI, then listens on http://localhost:8080
    ```

---

## Storage and migration recovery

The default configuration starts with volatile memory storage. Set `DATABASE_URL` for persistence. A configured database that fails to connect or migrate stops startup by default. Development deployments of the single `default` workspace can set `ALLOW_MEMORY_FALLBACK=true` to allow volatile memory storage after an initialization error. Schema binding and execution ownership failures still stop startup. [Deployment modes](docs/build-and-deploy.md)

The original version 4 artifact migration could leave PostgreSQL at dirty version 4. For that specific failure, stop the server, take a backup, and confirm both conditions in the application schema:

- `schema_migrations` contains `version = 4` and `dirty = true`.
- The `artifacts` table is absent and the version 3 schema is intact.

Run the following from the repository root with the same database URL the server uses.

```bash
migrate -path migrations -database "$DATABASE_URL" force 3
migrate -path migrations -database "$DATABASE_URL" up
```

This reapplies the corrected version 4 migration and advances to the latest version. A clean database migrates automatically. Version 8 replaces a legacy single-column artifact foreign key and validates existing rows. If version 8 fails foreign-key validation on a version 7 database, its transaction rolls back. Back up the database, confirm dirty version 8 and that the version 7 schema is intact, reconcile the mismatched workflow/task records, then run `migrate … force 7` and `migrate … up` with the same options as above. Investigate other dirty states before changing the migration version.

## Usage

### Workflow Builder (UI)
The primary interface for designing and monitoring workflows.
- **Visual Design:** Drag and drop tasks and connect them to define dependencies.
- **Live Monitoring:** Watch execution progress in real-time with node status changes.
- **Agent Config:** Define agent roles, system prompts, and model assignments.

### CLI Tool (`orch`)
For headless execution of YAML-defined workflows, run the included example with a configured `GROQ_API_KEY`. The example specifies its provider and model in the workflow definition.
```bash
./orch examples/research_workflow.yaml
```

### API
The backend exposes a full REST API for programmatic integration:
- `POST /api/v1/workflows` saves a workflow definition. `PUT /api/v1/workflows/{id}` updates a definition.
- `GET /api/v1/workflows?limit=50` and `GET /api/v1/queues?limit=50` return an `items` array and an optional `nextCursor`. Pass that cursor as `after` for the next page. Use `search` to filter before pagination. Requests without pagination parameters retain the original array response.
- `POST /api/v1/workflows/{id}/execute` starts a workflow run.
- `GET /api/v1/events` lists recent execution events. Use `GET /api/v1/workflows/{id}/events` for a single workflow. For live-stream recovery, start with `GET /api/v1/events?cursor=latest` and pass the returned `cursor` back as the next request’s `cursor`. Continue immediately while `more` is true. A page with `reset` replaces the client’s local history after the store’s position resets.
- `GET /api/v1/metrics` reports workflow and queue counts, dropped live deliveries, and cumulative token totals from recorded executions. PostgreSQL retains the totals across restarts.
- `GET /api/v1/health` reports liveness and the selected storage mode. `GET /api/v1/ready` checks storage readiness and returns HTTP 503 if PostgreSQL is unavailable.

---

## Execution and access

The local server binds to `127.0.0.1`. Configure `SERVER_HOST` to choose another address. When `API_KEY` is set, the browser prompts for it and then uses a same-origin session. API clients can continue to use `X-API-Key` or a Bearer token. Keep the browser and API behind the same origin and configure the reverse proxy to preserve the public host and send `X-Forwarded-Proto: https` when it terminates TLS. Compose editing is disabled by default. Enable it with `ENABLE_COMPOSE_EDITING=true` and an API key where operators need access to the Compose file.

- Workflow creation rejects duplicate IDs. Updating a workflow replaces its definition. An edit or deletion receives HTTP 409 while the workflow is reserved. A second execution is also rejected unless the workflow uses the FIFO queue policy.
- A workflow defaults to `FAIL_FAST`. With `CONTINUE_ON_FAILURE`, independent branches continue, tasks that depend on unsuccessful work are skipped, and a required task failure still fails the workflow. An explicit task policy overrides the workflow scheduling policy for that task. Marking a task `CONTINUE_ON_FAILURE` tolerates its failure while still skipping descendants that require its output.
- The execution monitor lists pending approvals. API clients can read `GET /api/v1/approvals` and send its one-time ID as `{"approvalId":"…"}` to `POST /api/v1/workflows/{id}/tasks/{taskId}/approve` or the corresponding `/reject` endpoint. The CLI accepts `y` to approve and treats rejection or end-of-input as a task failure.
- Artifact queries accept `workflowId`, `runId`, and optional `taskId`. The workflow view shows current outputs. Selecting a run shows its own outputs, even after editing, rerunning, or deleting the workflow.
- Resume creates a continuation from the selected run’s saved definition. It reuses completed outputs and asks again for unfinished approvals. An older run can resume without replacing the current workflow definition. Resuming unfinished tasks can repeat billable work. Uncertain side effects require resolution through the effect ledger before replay.

## Execution history and restart behavior

PostgreSQL stores the workflow and agent snapshot, task states and attempts, artifacts, approval decisions, checkpoints and audit events for each run. The in-memory mode keeps the same history for the lifetime of the process.

- Start a run with `POST /api/v1/workflows/{id}/execute`. The 202 response includes `runId`, and the `Location` header points to its detail.
- List runs with `GET /api/v1/executions`. The endpoint accepts `workflowId`, `limit`, and `before` with the ID of the last run from the previous page.
- Use `GET /api/v1/executions/{runId}` for the immutable definition and current run details, and `GET /api/v1/executions/{runId}/events` for its audit history.
- Use `POST /api/v1/executions/{runId}/cancel` for active runs and `POST /api/v1/executions/{runId}/resume` to create a continuation from a failed, canceled, or interrupted run. Send the same `Idempotency-Key` on retry of a start or resume request to recover the already-admitted run ID.

Run one executor per PostgreSQL schema. Startup acquires an advisory lock and advances the execution ownership generation. Previously running executions become `INTERRUPTED`, completed outputs remain available, and pending approvals expire. Eligible queued runs start automatically from their saved definitions after activation. Queued goals and legacy app runs with unverified ownership are interrupted. Previously running work requires explicit continuation. [Startup and recovery](docs/execution-flows.md#server-startup-and-shutdown)

Migration 10 leaves pre-existing workflow definitions and task rows in place and preserves their audit events without assigning them new run IDs. Archived artifacts are available at `GET /api/v1/artifacts?legacy=true`. Legacy checkpoints have no reliable run identity and are excluded from run resume.

## Scoped workflow triggers for CI

With `API_KEY` configured, set `WORKFLOW_TRIGGER_KEYS_JSON` on the server to a JSON object that maps each approved workflow ID to a distinct credential. Use a randomly generated credential of 32–256 printable non-space ASCII characters without commas. Keep each credential in the CI secret store and give it to trusted jobs for that workflow. Restart the server to apply changes.

1. Send `POST /api/v1/workflows/{id}/execute` with the scoped credential in `Authorization: Bearer …` or `X-API-Key`, and a stable `Idempotency-Key` for this logical CI run. Reuse it on request retries. Use a new key for an intentional new run.
2. On HTTP 202, poll the relative URL in `Location` with the same credential. It returns `runId`, `workflowId`, and `status`. Only `COMPLETED` indicates success. `FAILED`, `CANCELED`, and `INTERRUPTED` are terminal outcomes. Apply a polling deadline for runs that stay queued or running. If the start returns HTTP 409 while a run is being admitted or another run is active, retry with the same key and bounded backoff.

The credential can start the configured workflow’s current definition and poll known run IDs for that workflow. Approvals, cancellation, edits, and access to execution details and artifacts require operator authorization. PostgreSQL preserves the deduplication record across restarts. See the [scoped CI workflow trigger guide](docs/operations.md#scoped-ci-workflow-trigger) for setup and pilot verification.

## Workflow tools and advanced tasks

```bash
./orch lint -json examples/branch_and_iteration.yaml
./orch scaffold -id draft -name "Draft workflow" -o draft.yaml
./orch trace -api http://127.0.0.1:8080/api/v1 RUN_ID
./orch replay RUN_ID
```

Linting and scaffolding run offline. The scaffold command prints YAML by default and creates a new YAML or JSON file when given `-o`. `trace` reads recorded events, and `replay` exports a finished run’s stored definition, results, analytics, and ordered events as JSON. Both use `ORCH_API_URL` and `API_KEY` when configured. Replay makes no provider calls.

The execution monitor reports elapsed duration, model token usage, and p50/p95 provider response latency. Set `MODEL_PRICING_JSON` to a JSON map keyed by `provider/model` to estimate USD cost from reported usage. Each model needs both `inputUsdPerMillion` and `outputUsdPerMillion`. The monitor identifies unpriced calls separately. The estimates exclude any usage the provider did not report.

The included [branch and iteration workflow](examples/branch_and_iteration.yaml) demonstrates these task options.

| YAML option | Behavior |
| --- | --- |
| `when` | Reads the output of a direct prerequisite at `source.path`. Supports `equals`, `not_equals`, `exists`, and `not_exists`. Comparisons accept JSON scalars. A missing path matches only `not_exists`. |
| `join: any` | Continues when at least one prerequisite completed and the remaining prerequisites were skipped by branch conditions. Failed or canceled prerequisites block the join. The default `all` requires every prerequisite to complete. |
| `for_each` | Reads an array from a direct prerequisite. Set a limit from 1 to 100. Items run in order with per-item retries and produce an `items` array. An output schema applies to each item result. A worker receives `iteration_item` and `iteration_index`. Agent prompts can use `{{item}}`, `{{item.field}}`, and `{{index}}`. Iteration indexes start at zero. |
| `context` | Sets `window_tokens` and `max_output_tokens` for the selected model. The assembler reserves space for output and images, applies a conservative UTF-8 text estimate, and prioritizes the current item and direct dependencies over other artifacts. |
| `images` | Adds up to two inline PNG or JPEG inputs to a task using `mime_type` and standard `base64` fields. Each image is limited to 256 KiB and 1,024 pixels per side. Select a vision-capable model. |

REST accepts the same structure under `options` with camelCase fields such as `forEach`, `taskId`, `mimeType`, `windowTokens`, and `maxOutputTokens`. The builder’s Advanced tab accepts that JSON and preserves it on save. Resuming a run retries an unfinished iteration task as a whole. Completed tasks are reused as usual.

Inline images are encoded for the existing OpenAI, Anthropic, Gemini, and Groq adapters using their request formats. [OpenAI image inputs](https://developers.openai.com/api/docs/guides/images-vision) · [Anthropic vision](https://platform.claude.com/docs/en/build-with-claude/vision) · [Gemini image inputs](https://ai.google.dev/gemini-api/docs/image-understanding) · [Groq vision](https://console.groq.com/docs/vision)

## Testing

Run the Go race suite and the first-run smoke check.

```bash
make test
make smoke
```

Set `TEST_DB_URL` to a disposable PostgreSQL database to include the integration tests. The database user must be able to create and drop test schemas. With this variable set, connection and migration failures fail the suite. The forced restart and multi-schema restore drill additionally needs database creation permission and PostgreSQL client tools. [Testing commands](docs/testing.md#commands-and-tools)

```bash
cd ui
npm ci
node --test tests/*.test.mjs
npm run lint
npm run build
npx playwright-core install chromium
npm run test:browser
```

The browser smoke uses a fake provider and memory storage. [Verification details](docs/testing.md#reproduce-the-browser-smoke-test)

---

## Documentation

See the [Documentation Index](docs/README.md) for the full project knowledge base, or go directly to the main guides:

- [Architecture](docs/architecture.md) — System shape, runtime boundaries, and extension points.
- [Build & Deploy](docs/build-and-deploy.md) — Enterprise deployment modes, PostgreSQL migrations (`000001`–`000042`), backups, probes, and recovery playbooks.
- [Benchmark Evidence](docs/m04-benchmark-evidence.md) — M04 multi-tenant workflow & failure matrix verification results.
- [API Reference](docs/api-reference.md) — REST endpoints, pagination cursors, WebSocket events, and error behavior.
- [Security](docs/security.md) — Authentication, browser sessions, CSRF protection, and scoped CI credentials.
- [Testing](docs/testing.md) — Test suites, verification commands, and scope of evidence.
- [Operations](docs/operations.md) — Run modes, troubleshooting, migration recovery, and scoped CI triggers.
- [Roadmap](FUTURE_FEAT.md) — Implemented foundations, proposed extensions, and remaining deployment evaluation.

---

## License
This project is licensed under the MIT License - see the [LICENSE](LICENSE) file for details.
