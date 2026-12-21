# Services and observability

## Supporting services

- Secrets (`internal/secrets`) provides environment-backed credential lookup. The CLI and server share the provider setup path in config (`internal/config/providers.go`).
- Plugins (`internal/plugin`) defines local extension hooks and registration. The canonical runtime contracts are executor workers (`internal/executor/worker.go`) and providers (`internal/providers/provider.go`).
- HTTP client (`internal/httpclient/client.go`) performs context-bound JSON requests for the adapters. Provider-specific request headers can override its default Bearer authentication.

## Observer and operator metrics

The buffered audit observer (`internal/observer/audit.go`) emits structured logs. The store owns durable audit state with run and task transitions. Global delivery drops are counted independently from data retained for cursor backfill. Event paging (`internal/store/event_page.go`)

The metrics API (`internal/api/observability.go`) uses grouped workflow and queue counters, cached catalogs and token totals (`internal/store/token_totals.go`). Token totals update with deduplicated run usage events. Run analytics (`internal/observer/analytics.go`) powers the trace and CLI summaries, including p50/p95 latency and configured cost estimates. Generic metrics/tracing helpers in the observer package are available to embedded code. The supported CLI and server expose recorded trace through REST and CLI inspection. Trace API (`internal/api/analytics.go`)

## How usage becomes metrics and a run trace

| Stage | Source of truth and transformation |
| --- | --- |
| Successful model response | `AgentExecutor.Execute` emits a usage payload with model, provider, prompt/completion/total counts, provider-call latency in milliseconds and attempt metadata |
| Durable write | `publishEvent → SaveEvent` records a run-scoped event, then broadcasts it. Memory increments a copied in-process model counter after deduplication. PostgreSQL upserts the model rollup only for a newly inserted run-scoped usage event |
| Global metrics | `handleGetMetrics → ReadMetrics + CachedCatalog + ReadTokenTotals` reads workflow and queue counts, configured providers with cached catalogs, and usage grouped by model. It includes the live bus drop counter. It does not initiate catalog discovery or calculate per-run cost |
| First page of run trace | `handleRunTrace → GetRun → ReadTrace(usageOnly=true) → ModelUsage` reads run detail and groups usage by provider/model. It derives run duration from start and finish timestamps, counts stored attempts, and reports calls and latency when recorded |
| Cost estimate | For an applicable provider/model rate and present input/output counts, calculate `(input tokens × input rate + output tokens × output rate) ÷ 1,000,000`. Sum priced calls and report unpriced calls separately |
| Further trace pages | `handleRunTrace → ReadTrace(after=event ID)` reads another event page. The first page supplies the execution and analytics block, and the cursor pages accumulate the audit timeline |
| CLI usage summary and replay | A local successful CLI execution computes its usage summary from the memory run. CLI trace/replay fetches the recorded history from the server's trace API |

A provider failure before a usable response can leave no usage record. A successful response followed by a task validation or commit failure can leave a usage record and a failed task. Compare attempt history, usage records and task state together when investigating totals.

Decision and image workers reserve each call before dispatch and settle usage before processing the result. Decision calls use the model's text rates. `image.generate` uses the configured per-request estimate, which is stored in its run usage event so later pricing edits preserve the historical estimate. Workspace summaries use the usage reservation ledger, including calls from synchronous decision evaluation without a run ID. See [configuration](../configuration.md).
