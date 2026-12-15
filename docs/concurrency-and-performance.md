# Concurrency and performance characteristics

## Parallel execution

Kahn-style planning uses sorted stage frontiers. The executor admits up to 64 workflow reservations and runs at most 100 stage workers per stage. The global attempt semaphore defaults to 100. Workers hold attempt permits around active task calls and release them before retry delays and approval waits. Dependencies use completed state, branch skips and join policy. Planner (`internal/dag/topo.go`) · Admission (`internal/executor/admission.go`) · Executor (`internal/executor/executor.go`)

## Retry, supervision and shutdown

Retries honor cancellation, backoff and provider retry hints. Eligible fallback and retries share a per-item call budget. The supervisor selects overdue workflows using running-task deadlines and cancels only the matching run when available. Shutdown stops admission, cancels active work and sockets, joins components, and drains the event bus. Terminal writes have bounded cleanup contexts. Provider errors (`internal/providers/errors.go`) · Supervisor (`internal/executor/recover.go`) · Server (`cmd/server/main.go`)

## Event and projection costs

The bus queue holds 1,000 events and a WebSocket queue holds 256. Live overflow is observable through drop counts and can close a slow client. The execution monitor uses audited cursors to recover missed records. List projections page by key, and metrics use grouped counts plus a token rollup. Event bus (`internal/events/bus.go`) · WebSocket (`internal/api/websocket.go`) · Listing (`internal/store/listing.go`) · Metrics (`internal/store/metrics.go`)

## Local measurements

- Planning a 2,000-task chain took about 2.6 ms and a 2,000-task wide graph about 2.1 ms per operation.
- Indexed run lookup took about 1.5 µs compared with about 52 µs for a 2,000-artifact scan.
- A 1,000-artifact multilingual prompt with interpolation took about 0.52 ms and allocated 156 KB per operation after filtering the interpolation references. The prior measurement was 1.37 ms and 677 KB.
- PostgreSQL chose sequential scans at 10 rows and the listing indexes at 1,000 rows. Each tested listing page used one query.

Architecture follow-through benchmarks (repository reference `plan.md`) · PostgreSQL projection test (`internal/store/architecture_test.go`)
