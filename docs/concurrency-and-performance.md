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


## Repeatable catalog and shutdown checks

Run the catalog benchmark with `go test -run '^$' -bench '^BenchmarkCatalogPolling$' -benchmem ./internal/providers`. It uses four providers with a fixed 2 ms discovery delay. The cold case replaces entries between polls. The repeated case warms the registry before measuring it.

| Catalog case | Pre-architecture revision `7f2b1e6` | Current |
| --- | --- | --- |
| Repeated polling | 8.63 ms/op, four discoveries, 1,216 B/op, 17 allocs/op | 1.86 μs/op, zero discoveries, 752 B/op, 13 allocs/op |
| Cold polling | 8.62 ms/op, four discoveries, 1,216 B/op, 17 allocs/op | 2.22 ms/op, four discoveries, 4,419 B/op, 63 allocs/op |

The catalog measurements are from a local synthetic workload. The shutdown check `TestShutdownCancelsStoreReadAndJoinsSocket` measures cancellation of one blocked store read and joining one active loopback socket. In three local checks it reported 74–260 μs and no registered sockets left. That check measures the current shutdown path. The pre-architecture server lacked the same socket-drain boundary.
