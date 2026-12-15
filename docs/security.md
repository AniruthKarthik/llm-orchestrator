# Security and trust boundaries

## Authentication and browser access

The server binds to loopback by default. With `API_KEY` configured, administrator API calls can use `X-API-Key` or Bearer authentication. The browser logs in over the same origin and receives a signed, HttpOnly, SameSite Strict cookie. Session-backed writes require a same-origin request and `X-CSRF-Token`. Health, readiness and session endpoints are reachable without an existing session, and the SPA shell can load before login. Session middleware (`internal/api/session.go`) · [Configuration](configuration.md)

WebSocket authorization uses the administrator key or browser session. Upgrades with an Origin header must match the request origin or the single explicitly configured allowed origin. The REST CORS wildcard does not grant arbitrary WebSocket origins. WebSocket handler (`internal/api/websocket.go`)

## Inputs, scoped credentials and side effects

- Definition write operations have a 1 MiB body cap and use strict JSON decoding. Definition and DAG validation check input keys, limits, dependencies and graph options. HTTP middleware (`internal/api/server.go`) · Definition validator (`internal/dag/definition.go`)
- Compose editing needs an explicit opt-in and administrator credentials. The handler parses YAML and atomically replaces the local file. Compose handlers (`internal/api/server.go`)
- Configured CI credentials allow starting their approved workflow with an `Idempotency-Key` and polling its status. The status response is limited to identifiers and state. Approvals, cancellation, artifacts, trace and administration require ordinary authorization. Trigger auth (`internal/api/trigger_auth.go`) · Run handlers (`internal/api/executions.go`)

## Persistence and external services

Provider keys are read from environment-backed secrets. Browser login uses the runtime session API. Execution history can contain prompts, outputs and run artifacts, so protect administrator access, database storage, and the provider credentials. Maintain the same browser and API origin through the reverse proxy. Provider config (`internal/config/providers.go`) · Deployment instructions (repository reference `README.md`)

## How requests are admitted

| Caller | Decision in `authMiddleware` | Next check |
| --- | --- | --- |
| Health, readiness or session endpoint | Pass through the general API-key gate | Readiness checks storage. Login checks origin and key itself |
| SPA shell or service with no `API_KEY` | Non-API routes can load the shell. Empty API key disables the gate | The destination handler still validates its inputs |
| Administrator header credentials | `headerKey` uses a nonempty `X-API-Key` before checking for Bearer authorization. `validHeaderKey` compares hashes in constant time | The handler applies resource rules. Session CSRF is not part of the header-key path |
| Scoped CI key | `triggerRequest` looks up the hash and adds its workflow scope to the request context. Route matching admits just workflow execute and run status | Execute checks the same workflow ID and requires the idempotency key. Status masks a run outside the scope with 404. Disallowed routes return 403 |
| Browser session | Read and verify the cookie signature and expiry. Missing or invalid session gives 401 | GET and HEAD use the session without a CSRF header requirement. Other session operations require both exact same-origin and matching `X-CSRF-Token`, otherwise 403 |

### Browser login and expiry

`SessionGate → GET /session` checks for a valid browser session. With authentication enabled, `POST /session → sameOrigin → decodeRequest → keysMatch` requires the administrator key and exact origin. The server returns a CSRF token and a cookie named `orch_session`, scoped to `/api/v1`, with HttpOnly, SameSite Strict and a 12-hour expiry. HTTPS marks the cookie Secure. The signed payload binds the CSRF token to the expiry. The server initializes a new signing key on restart. Axios attaches the returned CSRF token to API requests and signals session expiry on a 401.

The origin comparison checks scheme and host, including port. TLS or `X-Forwarded-Proto: https` selects HTTPS for comparison. This is why a proxy needs to preserve the browser host and HTTPS metadata. A foreign origin allowed by REST CORS still cannot create a same-origin login or satisfy cookie-write CSRF. WebSocket admission has its own origin check in the upgrader and periodically rechecks authentication during heartbeat.

### Compose editing path

When enabled with an administrator key, `handleGetCompose` reads `docker-compose.yaml` and falls back to the example if absent. PUT decodes a JSON `content` field, parses the YAML and requires a nonempty `services` mapping. `writeComposeFile` writes a temporary file in the same directory, closes it and renames it over the target. This edits a configuration file only. It does not run Compose or restart services.


### Preflight and scoped key configuration

CORS sets its response headers and returns 200 for OPTIONS before the API-key gate. This preflight response does not authorize the following request. A session-backed mutation still needs the signed cookie, same-origin validation and the matching CSRF token. WebSocket origin checking is a separate upgrade decision.

`ParseWorkflowTriggerKeys` validates a single JSON object of valid, unique workflow IDs mapped to distinct key strings. Keys must be 32–256 printable non-space ASCII characters without commas, differ from `API_KEY`, and require a nonblank administrator key when any workflow scopes are configured. The server stores hashes mapped to workflow IDs. Admission and status check that resolved scope for each call.
