# Runtime contracts and invariants

## Three ways into the system

| Entry | Definition | Working state | Result |
| --- | --- | --- | --- |
| Web builder | Tasks and edges serialize to REST definition writes | Server's current workflow and selected run | Saved workflow, runnable plan, and live plus persisted execution state |
| REST | Strict JSON definition, full replacement on PUT | Server memory or PostgreSQL | HTTP 202 with a run ID after durable admission, then poll or subscribe |
| CLI | Strict YAML or JSON compiled locally | Process-local memory for ordinary execution | Printed task outputs and recorded usage. Trace and replay read the server independently |

## Definition and task contracts

| Rule | Meaning |
| --- | --- |
| Identity | Workflow and task IDs must be valid, with no spaces, control characters or path/query delimiters. IDs are at most 255 bytes. Task IDs are unique inside a workflow |
| Graph | At most 1,000 tasks. Dependencies must reference tasks in the graph and may appear once per task. Self-edges and cycles fail validation |
| Timeout and retry | Workflow/task timeout may be zero or up to 24 hours. Retry counts are 0–20. REST and CLI definition timeouts are milliseconds |
| Output | A string, integral number, boolean or object can satisfy the supported schema types `string`, `int`, `bool`, and `map`. A missing or incorrectly typed required value fails the attempt |
| Draft and execution | Definition validation allows drafts. Execution requires at least one task. A task selecting a provider must pair it with a model and use a registered provider |
| Runtime input | `dep_outputs`, `iteration_item`, and `iteration_index` are reserved keys for runtime data |

| Feature | YAML/CLI | REST JSON | Result |
| --- | --- | --- | --- |
| Task schema | `output_schema` | `outputSchema` | Validates output values before task completion |
| Approval | `requires_approval` | `requiresApproval` | Creates one pending decision on reaching that gate |
| Task delay bounds | `timeout_ms`, `max_retries` | `timeoutMs`, `maxRetries` | Deadline and retry count |
| Failure policy | `failure_policy` | `failurePolicy` | `FAIL_FAST` or `CONTINUE_ON_FAILURE` |
| Branch | `options.when` with `source.task_id`, `source.path`, `operator`, optional `value` | Same, with `source.taskId` | Checks a direct prerequisite's output |
| Join | `options.join` | Same | `all` is the default. `any` tolerates conditionally skipped prerequisites if another completed |
| Iteration | `options.for_each` with source and limit | `options.forEach` with source and limit | Reads a prerequisite array, processes ordered items with per-item retry, and returns an `items` array |
| Context | `options.context.window_tokens`, `max_output_tokens` | `windowTokens`, `maxOutputTokens` | Reserves input, media and output budgets |
| Image | `options.images` with `mime_type` and `base64` | `mimeType` and `base64` | Sends up to two inline PNG/JPEG images to a compatible model |

Conditions support `equals`, `not_equals`, `exists`, and `not_exists`. Comparisons use JSON scalar values. Only `not_exists` matches a missing path. Failed or canceled prerequisites block joins. An iteration limit is 1–100. A missing/non-array source or an array longer than its limit fails before the first item runs. An empty array completes with an empty items array. Numeric scalar comparisons treat equivalent numeric representations as equal. The aggregate workflow work budget is 2,000 units, counting a non-iterated task as one and an iterated task by its configured limit. Each input image is limited to 256 KiB and 1,024 pixels per side. The text budget is a conservative UTF-8 estimate. The current item and direct dependencies take precedence over other artifacts.

When a task names an agent ID, the executor resolves that stored agent first. An explicit provider and model on the task can create a local agent definition. Otherwise the executor looks for a worker registered under the task name and then tries router candidates. Each item can make at most `maxRetries + 1` task attempts. Provider calls share an overall cap of `maxRetries + 3`, with up to two fallbacks in an attempt where the failure is eligible.

## States and actions

| Object | States and transition rules |
| --- | --- |
| Workflow projection | `PENDING`, `RUNNING`, `COMPLETED`, `FAILED`. It reflects the current definition and the run that owns its projection |
| Run | Starts `QUEUED`, then `RUNNING`, then `COMPLETED`, `FAILED` or `CANCELED`. Startup reconciliation can change persisted queued/running state to `INTERRUPTED` |
| Task | Starts `PENDING`, becomes `RUNNING` or `SKIPPED`. Gated work can move through `WAITING_FOR_APPROVAL`. Completion, failure and cancellation are terminal states |
| Approval | Begins `PENDING`. The current decision moves once to `APPROVED`, `REJECTED`, or `EXPIRED` |

Workflow `FAIL_FAST` is the default. A workflow-level continue policy keeps independent branches running and still reports required failures. A task-level continue policy tolerates that task's failure for run completion while dependents remain blocked. With a task-level fail-fast policy, its failure stops further work even when the workflow allows independent branches to continue.

## Identity, ordering and writes

- A workflow reservation covers run admission and excludes concurrent replacement, deletion or a second active admission. A generated execution ID is stable across retries with the same idempotency key in the same start/resume scope.
- A queued run owns the workflow/agent snapshot. Resume from a failed, canceled or interrupted run creates a new run tied to its parent. The saved definition guides the continuation even if the editable definition has changed.
- Completed output is committed with its artifact. Worker prerequisite inputs are derived from the current run and are kept separate from the persisted definition. Run artifacts remain isolated even when two workflows reuse the same task ID.
- Instance shutdown cancels requests, active workflow contexts and sockets. Terminal writes have bounded cleanup time. Persistence failures are surfaced and live terminal notifications follow successful durable writes.
- Ordered audit cursors and recent event lists serve distinct access patterns. The global cursor follows stored sequence. Trace pages use a run-local event ID as a cursor. WebSocket events carry stable IDs for deduplicating the browser's merged view.

## Worked dependency example

A feeds B and C, and both feed D. The planner schedules A first, B and C together, then D. If B fails, D is blocked even if C completes. If B is skipped by a branch condition and C completes, D can run when it uses `join: any`. A continuation can reuse A or C if their outputs were committed, using the saved definition of the prior run.

[API reference](api-reference.md) · [Lifecycle scenarios](execution-flows.md) · [Storage map](data-model.md)
