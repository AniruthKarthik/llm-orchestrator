# Executor support types and policies

| Source | Behavior |
| --- | --- |
| `context.go` (`internal/executor/context.go`) | Per-run execution context, artifact registry, and local memory/tool access for embedded workers |
| `worker.go` (`internal/executor/worker.go`) | Canonical worker interface with caller context, execution context and task. Workers are registered by name |
| `router.go` (`internal/executor/router.go`) | Default role-based deterministic candidates and optional cost-aware ranking |
| `cost.go` (`internal/executor/cost.go`) and `result.go` (`internal/executor/result.go`) | Cost registry and executor result support |
| `limiter.go` (`internal/executor/limiter.go`) | Cancellation-aware concurrency semaphore and optional token bucket with input validation |
| `middleware.go` (`internal/executor/middleware.go`) | Task and workflow middleware composition and output validation |
| `recover.go` (`internal/executor/recover.go`) | Restartable supervisor for overdue runs and panic recovery middleware |
| `executor.go` (`internal/executor/executor.go`) | One retry path for workers and providers, with bounded delays, eligible fallback, and per-item budget |

The CLI and server register panic recovery outermost and output validation inside it. Approval waits and retry delay occur outside attempt permits. The stock executor uses the concurrency limiter. [Commands](commands.md) · [Concurrency](../concurrency-and-performance.md)

## Embedding boundaries

| Component | How a caller uses it | Lifecycle or constraint |
| --- | --- | --- |
| `WorkerRegistry` | Register a worker under a task name, then supply the registry when constructing the executor. A worker receives caller context, execution context, and an attempt task | Explicit agent or explicit provider selection takes precedence over lookup by task name. Registering a worker alone does not alter HTTP routes |
| `Provider` and `AgentRegistry` | Register an adapter or agent and direct a task to it through the definition. The run captures agent settings before work is admitted | Model requests use the provider registry. Worker registry fallback is separate from agent routing |
| `Plugin` and `ExecutionInterceptor` | An embedded integrator supplies a registry. The executor selects observer plugins that implement the interceptor interface for active attempts | Registration stores the plugin by ID and rejects a duplicate. It does not call the plugin's `Init`. Worker- and persistence-labelled plugins are not substituted for the normal worker registry or store by the standard executor |
| `ExecutionContext.Set/Get` | Embedded workers can pass temporary values through a synchronized per-run map | Map accesses are locked, but returned values are the values stored. Mutable objects still need caller coordination |
| `MemoryRegistry` and `ShortTermMemory` | Store or replace a memory object by ID. The basic memory implementation stores role/content messages, supports list copies, and can clear its history | This is a local extension point, not the execution history store. The default provider path does not automatically populate or read conversational memory |
| `ToolRegistry` and `ToolPolicy` | Register tools by name, identify their input schema, and grant or deny a tool per agent ID. Embedded integrations can consult `IsAllowed` and call `Tool.Execute` | An unlisted tool permission defaults to deny. The standard agent generation path does not dispatch model tool calls or invoke `IsAllowed` on their behalf |

## Supervisor path

`Supervisor.Start` is idempotent while active and creates a cancellable background loop. The server schedules checks every 30 seconds. `checkStuckTasks → ListOverdueWorkflows` looks for projected running tasks with a start time and positive timeout that exceeded their deadline plus a five-second grace. It cancels the exact workflow and run if a run ID is present. A race with replacement or completion cannot cancel a different active run by that run-specific path. The legacy path without a run ID calls workflow cancellation. A query error is logged and the next tick can retry. `Stop` cancels the loop, waits for it and clears its running marker so it can be started again.
