# HTTP API reference

All paths below are relative to `/api/v1`. Errors are JSON objects with an `error` string. Optional API authentication accepts an administrator header key, a browser session, or a scoped trigger key on its two supported routes. Health, readiness, and session routes bypass the shared API-key middleware. The login handler validates the key and request origin. Routes (`internal/api/server.go`) · [Security](security.md)

## Endpoint catalog

| Method and path | Request and result |
| --- | --- |
| GET `/health` | 200 liveness with `status` and `storageMode` |
| GET `/ready` | 200 when ready, 503 when configured PostgreSQL fails its ping |
| GET, POST `/session` | GET reports `authenticated` and `csrfToken`. POST takes `{apiKey}` and issues a session cookie for a valid same-origin login |
| GET `/meta/providers` | Provider catalog with `name`, `models`, and optional `catalogError` |
| GET, PUT `/config/compose` | Opt-in route. GET returns YAML text. PUT takes `{content}`, parses the YAML and atomically replaces the local file |
| GET `/workflows` | Workflow records with task counts. Opt into paging with `limit` or `after` |
| POST `/workflows` | Validates and atomically creates a definition. Returns 201 or 409 for an existing ID |
| GET `/workflows/{id}` | Workflow record and task map keyed by ID |
| GET `/workflows/{id}/plan` | Graph stages, nodes, and edges |
| GET `/workflows/{id}/events` | Recent workflow audit records, up to 500 |
| PUT, DELETE `/workflows/{id}` | Replace the full definition or delete its current projection. A concurrent reservation returns 409 |
| POST `/workflows/{id}/execute` | 202 with `status`, `workflowId`, `runId`, and `runStatus` plus a `Location` header. An optional `Idempotency-Key` recovers the admitted run on retry |
| GET `/approvals` | Currently pending decisions |
| POST `/workflows/{id}/tasks/{taskID}/approve`, `/reject` | Send `{approvalId}`. A stale or previously decided ID returns 409 |
| GET `/executions` | Run summaries filtered by optional `workflowId`, `before` run ID and `limit` |
| GET `/executions/{runID}` | Run summary, immutable definition, tasks, attempts, artifacts, and approvals |
| GET `/executions/{runID}/status` | Run ID, workflow ID and status. A scoped key can read matching workflow runs |
| GET `/executions/{runID}/events` | Recent run audit records with optional `limit` |
| GET `/executions/{runID}/trace` | First page includes execution detail and analytics. Follow `next` with `after` for more events |
| POST `/executions/{runID}/cancel` | 202 for cancellation of an active run |
| POST `/executions/{runID}/resume` | 202 for a new continuation from a failed, canceled, or interrupted run. Accepts `Idempotency-Key` |
| GET `/agents` | Saved agent records plus registry-only agents |
| GET `/artifacts` | Accepts `workflowId`, `runId`, and scoped `taskId`. Use `legacy=true` for archived artifacts without run IDs |
| GET `/queues` | Pending, running, and approval-waiting tasks. Opt into projected pages with `limit` or `after` |
| GET `/metrics` | Workflow counts, queue counts, cached provider catalog, dropped deliveries, and cumulative recorded token usage |
| GET `/events` | Recent events, optionally filtered by `workflowId`. Cursor mode returns a page instead of the legacy array |
| GET `/ws` | Upgrades to an authenticated, origin-checked live event stream |

## Request contracts

Workflow writes accept `id`, `name`, `description`, `failurePolicy`, `timeoutMs`, and `tasks`. Task fields include `id`, `name`, `description`, `input`, `dependencies`, `provider`, `model`, `systemPrompt`, `outputSchema`, `failurePolicy`, `requiresApproval`, `maxRetries`, `timeoutMs`, and `options`. Missing IDs can be generated during definition creation. Provider configuration can be incomplete in a draft. If a task selects a provider at execution time, the provider and model must be paired and the provider registered. Write bodies are capped at 1 MiB. Definition JSON rejects unknown fields. Typed store results map to 400, 404, 409, and 503. Unexpected errors receive 500. Workflow handlers (`internal/api/workflows.go`) · Middleware (`internal/api/server.go`)

Workflow and queue pages return `{items, nextCursor?}`. Use `after` with the returned cursor and `search` for case-insensitive filtering before pagination. `limit` accepts 1–200. The original array responses remain available with neither pagination parameter. Listing handlers (`internal/api/listing.go`)

For event recovery, begin with `cursor=latest`, then send the returned numeric `cursor`. The response includes `events`, `cursor`, `more`, and optional `reset`. Follow pages immediately when `more` is true. Replace cached history on `reset`. Event handling (`internal/api/observability.go`) · Event page storage (`internal/store/event_page.go`)

## Metrics response

`tasksInQueue` sums pending and running tasks. `queueCounts` also reports approval waits. `tokenUsage` contains prompt, completion and total tokens globally and by model from recorded run events. PostgreSQL keeps these totals across restarts. `droppedLiveEvents` reports dropped deliveries, and polling metrics uses the cached provider catalog. Metrics handler (`internal/api/observability.go`)

## Response identifiers and units

- A run summary returns `id`, `workflowId`, `status` and `createdAt`, with parent ID, error and execution timestamps when applicable. Detail has `definition`, `tasks`, `attempts`, `artifacts` and `approvals`.
- Audit rows contain `id`, `type`, `workflowId`, optional `runId` and `taskId`, timestamp and payload. Stored cursor results also include `sequence`. Run trace accepts a run-local event ID as `after` and returns up to 100 events per page.
- Run analytics reports number of attempts, priced/unpriced calls and model groups with duration/latency in milliseconds and estimated cost in USD where sufficient pricing and usage data are available.
- Global metrics fields include `activeWorkflows`, `completedWorkflows`, `failedWorkflows`, `pendingWorkflows`, `totalWorkflows`, `tasksInQueue`, `queueCounts`, `providersOnline`, `providers`, `droppedLiveEvents`, and `tokenUsage`. The latter contains `totalPromptTokens`, `totalCompletionTokens`, `totalTokens` and `byModel`.

## Frontend API use

The Axios client defaults to `/api/v1` and supports `VITE_API_URL`. It sends the current CSRF token on browser session writes and clears local session state after an unauthorized response. [Frontend foundation](modules/frontend-foundation.md)

## Which handler is called?

| Operation | Function and owning file | Calls past the HTTP boundary |
| --- | --- | --- |
| Session status and login | `handleGetSession`, `handleCreateSession` in `internal/api/session.go` | `sessionCSRF`, `sameOrigin`, key check and local session signing |
| Workflow create/replace/delete | `handleCreateWorkflow`, `handleUpdateWorkflow`, `handleDeleteWorkflow` in `workflows.go` | `makeDefinition`, reservation for update/delete, store definition mutation |
| Workflow list/detail/plan | `handleListWorkflows`, `handleGetWorkflow`, `handleGetWorkflowPlan` in `workflows.go` | Legacy list or paged projection, record conversion, planner |
| Start | `handleExecuteWorkflow` in `workflows.go` | Trigger checks, idempotent lookup, `Reserve`, `PrepareRun`, `launchExecution` |
| Pending approvals and decisions | `handleListApprovals`, `handleApprovalDecision` in `workflows.go` | `PendingApprovals`, `DecideApproval`, `DecideRunApproval` |
| Execution list/detail/status/events | `handleListExecutions`, `handleGetExecution`, `handleExecutionStatus`, `handleRunEvents` in `executions.go` | `ListRuns`, `GetRun`, `GetRunSummary`, `ListRunEvents` |
| Cancel or continue | `handleCancelExecution`, `handleResumeExecution` in `executions.go` | Run ownership check and `CancelRun`, or `PrepareResume` and `launchExecution` |
| Detailed trace | `handleRunTrace` in `analytics.go` | `GetRun` and `ModelUsage` for initial metadata, then `ReadTrace` for event pages |
| Providers, agents, artifacts and queue | Resource handlers in `resources.go` | Model catalog refresh, saved/registered agents, run or projection artifact reads, and queue projections |
| Workflow/queue paging | `handleWorkflowPage`, `handleQueuePage` in `listing.go` | `ListWorkflowPage`, `ListQueuePage` with one extra item for next-page detection |
| Global events and metrics | `handleListEvents`, `handleGetMetrics` in `observability.go` | Recent audit array or storage cursor, grouped counters, cached catalog and persisted token totals |
| WebSocket | `handleWebSocket` in `websocket.go` | Upgrade and event-bus subscriptions with bounded buffered delivery |
| Health, readiness and compose file | Handlers in `server.go` | Readiness pings PostgreSQL. Compose edit requires a YAML document with a nonempty services mapping and uses atomic file replacement |

A request first gets a context that ends on server shutdown, then traverses request logging, CORS, authentication and the write-body cap. A 413 means the body exceeded the cap during decoding. A 400 means input or validation failed. A 401 means authentication is missing or failed, while a 403 can indicate invalid CSRF/origin or a scoped credential attempting a prohibited operation. A 503 can mean database unavailability, shutdown, or exhausted admission capacity.

## Pagination and compatibility cases

| API | Order and cursor | Invalid or empty case |
| --- | --- | --- |
| Paged workflows | Ascending workflow ID. The next cursor is the last visible workflow ID. `search` matches name or description | Missing limit defaults to 100 in page mode. A provided limit outside 1–200 gives 400. An empty search includes all workflows |
| Paged queues | Ascending status, workflow ID, then task ID. The cursor is an opaque URL-safe encoding of that tuple. Search matches task ID, workflow ID, or name | Malformed cursor gives 400. The legacy array route can return full task records; the paged route returns list projections |
| Execution history | Newest first by `(createdAt, id)`. Use the last run ID as `before` with the same workflow filter | A missing or incompatible cursor returns 404. Missing, invalid, or out-of-range limit uses 100 |
| Run trace | Ascending `(timestamp, id)`. On the first page include execution and analytics. Later pages follow `next` as `after` and return events | A cursor must identify an event in that run. The CLI checks for a repeated cursor and stops with an error |
| Global audit feed | Ascending commit sequence for cursor backfill. Start at `latest` or send a nonnegative number | Invalid cursor gives 400. A response can contain no matching events and still advance the cursor. See [Storage cursor behavior](modules/storage.md#sequence-and-cursor-recovery) |

## Example lifecycle for an API client

1. As an administrator, POST a named definition with two tasks, where B depends on A and B requires approval. Save the workflow ID returned in the 201 response.
2. POST its execute route with a key such as `delivery-001`. Save the returned `runId` and Location. Retrying that same operation and key recovers the run ID even if your earlier response was lost.
3. Poll `/approvals`. Select an approval matching the returned run and task B, then POST `/workflows/{id}/tasks/B/approve` with the returned `approvalId`. Approval of a different run or repetition of a consumed ID conflicts.
4. Poll run status or detail, then use `/executions/{runID}/trace` for detailed event order. Query artifacts by `runId` to keep the output tied to that run even after the workflow changes.
5. If the run is canceled or failed and you choose Resume, POST its resume route with a fresh key for the continuation. Inspect the new run ID. The parent retains its previous state and artifacts.

A scoped CI credential uses the execute and status subset of this example. It must supply an idempotency key for its authorized workflow. A status lookup for another workflow's run returns 404, while attempting an entirely different protected operation with the scoped credential returns 403.

## Artifact retrieval

`handleListArtifacts` first checks that a `taskId` filter is scoped by `workflowId` or `runId`. It then chooses one of four sources. An explicit legacy request reads the archive and cannot also specify a run. A run ID loads the run's artifact records and, if a workflow ID was supplied, verifies it owns the run. A workflow ID without a run reads that workflow's current projection. An unfiltered request reads all current artifact projections. Task filtering happens within the selected source. Results sort newest first and resolve equal timestamps by ascending artifact ID.

For example, a query with `runId=R1&workflowId=W2` gives 404 when R1 belongs to W1. A query with `taskId=A` alone gives 400 rather than choosing between unrelated workflows that reuse A. After a newer run replaces a projection, querying W1 without a run ID shows the new current results while `runId=R1` still reads R1's history.

## Event retrieval choices

Use the global cursor endpoint for browser backfill across many workflows or supply its workflow filter. The workflow recent events endpoint reads up to 500 recent entries across that workflow. The run recent events endpoint reads only the selected run and normalizes absent or out-of-range limits to 100. These recent arrays are displayed in timestamp order, while the durable backfill cursor uses sequence ordering. Use the run trace when you also need the immutable definition, stored task/approval/attempt state, and model analytics. Pagination of a run trace remains scoped to that run.

## Agent infrastructure endpoints

| Endpoint | Role | Behavior |
| --- | --- | --- |
| `POST /api/v1/decisions/classify` | Operator / Owner | Classifies a single `input` payload against `spec` using a pluggable non-generative backend (`spec.backend`) or LLM target. Returns `403` on `local_only` violation and `429` on exhausted budget. |
| `GET /api/v1/mcp/servers`, `GET /api/v1/mcp/servers/{id}` | Any member | Lists or reads registered external MCP server definitions. |
| `PUT /api/v1/mcp/servers/{id}`, `DELETE /api/v1/mcp/servers/{id}` | Owner | Creates, updates, or deletes a persistent MCP server (`http`, `streamable_http`, `sse`, `stdio`) with strict host/command allowlists and credential binding. |
| `POST /api/v1/mcp/servers/{id}/tools` | Operator / Owner | Runs `initialize` + `tools/list`, returning sanitized schemas, `sideEffect` classification, and `actionRevision`. |
| `POST /api/v1/goals` | Operator / Owner | Starts a goal and reports `planner` as `llm` or `capability` in the 202 result. |
| `GET /api/v1/goals` | Any member | Lists goal coordinator runs with optional `status`, `before`, and `limit` (1–100, default 25) parameters. |
| `GET /api/v1/goals/{runID}` | Any member | Returns status, `goal`, persisted `plan` (`GoalPlanSnapshot`), handoff trace, and merged output. |
| `POST /api/v1/files`, `PUT /api/v1/files/{id}` | Builder / Operator / Owner | Enforces configurable `MAX_FILE_BYTES` (default `8388608` / 8 MiB, max `67108864` / 64 MiB). |

Set `usePlanner: true` to require LLM planning. The configured default model can be overridden with `plannerModel` and an optional `plannerProvider`. Supplying a planner override also requests LLM planning. Requests without either planner selection use capability matching. A requested planner without an available connection returns 503. Invalid planner output returns 400 before run admission. Exhausted goal or workspace budget returns 429. Planner calls count against both budgets, including calls that return invalid plans. The optional `privacy: "local_only"` requires local routing for the planner and specialist tasks.

### Start a goal from chat

- In Slack, send an app mention followed by `goal <text>`. Subscribe the app to `app_mention` and use `POST /api/v1/channels/slack/events` as the Events API callback. [Slack app mention event](https://docs.slack.dev/reference/events/app_mention/)
- In WhatsApp, send `goal <text>` to the mapped business phone number. The signed message must include a timestamp within five minutes of the server clock.
- In Discord, use the `/goal` application command with its string `prompt` option. The acknowledgement includes the goal run ID.

The sender needs an active channel identity and a live operator or owner role in an allowed room. The command uses capability matching and the existing goal size limit of 16 KiB. The workspace can enroll up to 30 chat goals per minute, subject to its concurrent run quota. Delivery IDs and admitted runs commit together. Repeated deliveries are acknowledged without creating a second goal.

### Automatic recall

Set `options.recall.knowledge: true` or `options.recall.memory: true` on an agent task in a workflow definition. Both default to off. Knowledge recall searches from the task prompt or run goal using the admitted actor’s live access. Set `options.recall.connectorId` to narrow results to one connector. Explicit `memory_context` or `knowledge_context` input takes precedence for that source.

The agent receives up to four recent memories and up to four authorized active knowledge excerpts with citations. Workspace memories are available to all agent tasks. Private memories require an explicit binding to their owning agent. Retrieved context is redacted and fenced as reference data within the task’s context budget. A `local_only` route uses lexical recall when the configured embedding provider is external. The knowledge search API also accepts a `connectorId` filter.

### Model connection telemetry

`GET /api/v1/models/connections` and `GET /api/v1/models/connections/{id}` include a `telemetry` object after the connection has handled a model call. It reports `sampleCount`, `successCount`, `errorCount`, `averageLatencyMs`, `lastLatencyMs`, and `lastObservedAt`. The running server keeps the latest 64 generation calls per connection, for up to 256 recently used connections per workspace. Measurements cover dispatched calls, including planner and decision generation. Local rate-limit rejections and canceled calls are excluded. The router continues to order connections by configured policy and enforce privacy ceilings.

### Sandbox task results

A `sandbox.run` workflow task reports its `executionMode` as `external_worker` or `http_fixture`. The `isolated` field reports server-attested isolation and is false for both modes. For named jobs, use the returned `externalRef` to correlate the durable assignment. [Execution boundary](runtime-contracts.md#sandbox-execution-boundary)
