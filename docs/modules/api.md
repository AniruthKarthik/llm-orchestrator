# HTTP API server

## Server lifecycle, routes and middleware

`Server.Routes` registers REST, WebSocket, health/readiness and session endpoints and serves the built SPA when present. Request contexts derive cancellation from the server lifecycle. Middleware handles logging, CORS, authentication and write body limits. Shutdown stops executor admission and cancels and joins active WebSocket handlers. Server (`internal/api/server.go`) · Session middleware (`internal/api/session.go`) · WebSocket handler (`internal/api/websocket.go`)

## Resource handlers

| Source | Responsibility |
| --- | --- |
| `workflows.go` (`internal/api/workflows.go`) | Decode and validate definitions, create or replace atomically, plan, execute and resolve approvals |
| `executions.go` (`internal/api/executions.go`) | Idempotent admission, run listing/detail/status/events, cancel and resume |
| `analytics.go` (`internal/api/analytics.go`) | Paginated trace and run analytics |
| `observability.go` (`internal/api/observability.go`) | Recent and cursor-based audit views plus metrics |
| `resources.go` (`internal/api/resources.go`) | Provider catalog, agents, scoped artifacts and legacy queue view |
| `listing.go` (`internal/api/listing.go`) | Workflow and queue keyset paging and search |
| `trigger_auth.go` (`internal/api/trigger_auth.go`) | Scoped CI credentials and route constraints |

## Error and authorization boundaries

Workflow operations share a store error mapper. Active workflow reservations or stale approval IDs produce conflict responses. A missing record is distinct from a storage outage. Scoped trigger calls can start one authorized workflow and read its status. The normal execution detail and trace require standard authorization. [Endpoint catalog](../api-reference.md) · [Security](../security.md)
