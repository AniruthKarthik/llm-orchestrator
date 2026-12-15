# Error handling, logging and monitoring

## Error propagation

The stores distinguish missing records, conflicts, invalid values and unavailable storage. HTTP maps them to 404, 409, 400 and 503 respectively. Unexpected internal errors are logged and returned as a generic 500 response. Definition creation/replacement and task completion use atomic writes. Store errors (`internal/store/postgres_errors.go`) · Workflow handlers (`internal/api/workflows.go`)

The executor uses bounded cleanup contexts to persist terminal task and run states when the execution context is canceled. An explicit task failure policy governs whether unrelated work continues and whether its failure is required for the run outcome. Dependency failures still block downstream work. Executor (`internal/executor/executor.go`)

Providers classify cancellation, configuration failures, throttling, transient failures and invalid responses. Eligible fallback is limited, retries respect `Retry-After`, and an invalid or empty result becomes an error. Provider errors (`internal/providers/errors.go`)

## Logging and monitoring

The server loads dotenv before setting the slog level. HTTP requests and the buffered observer emit structured logs. Transactional audit records back execution history. Bounded live delivery has drop counters, heartbeats and write deadlines. The monitor recovers persisted events with its cursor. Server (`cmd/server/main.go`) · Audit observer (`internal/observer/audit.go`) · Observability handlers (`internal/api/observability.go`)

`/health` provides liveness, `/ready` checks storage, and `/metrics` exposes workflow and queue counts, provider catalog state, live delivery counts and token totals. Per-run trace analytics include provider response latency and estimates when rates are configured. [API reference](api-reference.md)
