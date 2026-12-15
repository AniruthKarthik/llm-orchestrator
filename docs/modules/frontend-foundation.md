# Frontend foundation

## Routing and session

The React root mounts the application, route tree and shared layout. Main pages are lazy-loaded. `SessionGate` checks the runtime session and prompts for an administrator key when required. Axios defaults to the relative `/api/v1` base and adds the current CSRF token as a default header for authenticated browser requests. The server validates it on state-changing session requests. Routes (`ui/src/App.tsx`) · SessionGate (`ui/src/components/layout/SessionGate.tsx`) · Client (`ui/src/api/client.ts`)

## Live events and shared state

The layout owns one WebSocket and exposes connection state, up to 200 recent events, and listener registration through `WsContext`. Reconnect runs after a three-second delay. Executions reconciles stored cursor pages with live events and deduplicates by event ID. The same layout's metrics poll shares Zustand state with Dashboard and Queues. WebSocket hook (`ui/src/hooks/useWebSocket.ts`) · Event merge (`ui/src/lib/executionEvents.ts`) · Workflow store (`ui/src/store/useWorkflowStore.ts`)

## Resources and helpers

`usePagedResource` manages server-side search and cursor navigation, aborts superseded reads, coalesces refreshes and supports periodic polling. The storage mode hook queries health and defaults its local display to memory on a failed probe. Theme state, class-name merging and notifications have independent helpers. TypeScript records cover workflow task options, events, and provider discovery errors. Pagination hook (`ui/src/hooks/usePagedResource.ts`) · Storage hook (`ui/src/hooks/useStorageMode.ts`) · Types (`ui/src/types/index.ts`)

## Which page reads which state?

| Browser entry | Client sequence | State and conflicts |
| --- | --- | --- |
| First page load | `App → SessionGate → GET /session`. If unauthenticated, submit API key through POST `/session`. Store returned CSRF token in Axios defaults, then mount protected layout and socket | Cookie belongs to the browser. API authentication state is refreshed when the client raises a session-expired event after a 401 |
| Workflows list | `WorkflowsPage → usePagedResource → GET /workflows` with search, cursor and 50-item limit. Subscribe to workflow events and refresh on reconnect | Page items are current projections, not run history. Change query cancels its old request. Previous uses the prior saved cursor |
| Builder route | `loadWorkflow` reads workflow detail and `loadExecutionPlan` requests graph/stage data separately. Clicking a node aborts the old artifact request and queries with workflow and task ID | Status comes from workflow-matching live events and plan reload on terminal workflow events. The builder keeps up to 200 log entries. It reads current artifacts, while earlier run artifacts are in Execution History |
| Queues | `QueuesPage → usePagedResource → GET /queues` with search and a 50-item page. Poll every five seconds and refresh on task events or reconnect | Only pending, running, and approval-waiting tasks appear. A refresh that arrives mid-request is coalesced into one later refresh after a short delay |
| Executions live view | `ExecutionsPage → useWsContext` for live events and GET `/events?cursor=latest` to start durable backfill. Poll at five seconds and re-run the effect on connectivity changes | Hook keeps 200 live events. Page keeps the latest 500 backfilled records and deduplicates history plus live by event ID. The stored cursor is independent of browser render order. Reset replaces the local history window |
| Approve/reject card | Poll GET `/approvals` every two seconds. Filter by selected run and POST the decision with the ID. On success remove that card from local state | The backend owns whether the decision is still pending. Polling and local removal are display mechanisms |
| Execution history | `ExecutionHistory` uses optional workflow filter and GET `/executions` with a 30-item limit. The newest page refreshes at three seconds. `RunDetails` reads the first trace page, refreshes active runs at 1.5 seconds, and appends later events using `next` as `after` | Run detail loads immutable definition, tasks, attempts, outputs and analytics. Cancel reloads status, while resume shows a link to the child. It retains one resume idempotency key across failures until a successful response |
| Sidebar and dashboard metrics | Layout and dashboard use the shared Zustand metrics state. The layout poll runs every ten seconds, accounting for request completion time | Server calculates counts and tokens. The metrics widget consumes snapshots rather than counting event frames |

A single layout WebSocket carries bounded live delivery. Its hook retries after a three-second delay. Backend sockets send ping frames every 25 seconds, allow 60 seconds for reads with pong renewal, and bound writes to five seconds. A full 256-entry per-connection queue records a drop and closes that connection. If the backend restarts with authentication enabled, its in-memory signing key changes and the earlier browser session must be re-established.
