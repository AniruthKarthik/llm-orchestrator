# Technical concepts as implemented here

- **DAG planning.** An indegree frontier groups ready tasks. Tasks must also pass runtime dependency and branch gates. A conditional skip can be tolerated by `join: any` when at least one prerequisite completed.
- **Repository pattern.** The executor and API use storage interfaces and JSON-facing records. Type-safe error categories cross the storage boundary. Memory and PostgreSQL preserve matching run semantics with different lifetimes.
- **Middleware.** Task middleware wraps handlers for output validation and panic recovery. Workflow middleware wraps the lifecycle entry. Plugin hooks provide additional in-process extension points.
- **Live and durable events.** A transactional audit record is the history source. The event bus gives low-latency bounded delivery. Clients use cursors and IDs for recovery.
- **Context assembly.** Task instructions and dependency context are scoped to one run and stage. The prompt assembler resolves artifact references, iteration placeholders and image reserves under an estimated model budget.
- **Human approval.** A decision targets one pending approval ID. Store transitions serialize approval, rejection and expiry. The worker permit is available to other attempts while approval is pending.
- **Retry and recovery.** Cancellation ends work. Transient failures can use capped retry delays and limited fallback. Startup launches eligible queued runs. Previously running executions are interrupted and require explicit continuation, which reuses completed outputs.
- **Provider adapters.** One generation interface serves four wire formats. Catalog lookup is independently cached and exposes partial provider failures.
- **Browser synchronization.** Zustand shares metrics and resource state. A single layout socket feeds live events. Paginated views cancel obsolete reads and reconcile current state.

[Architecture](architecture.md) · [Runtime contracts](runtime-contracts.md)
