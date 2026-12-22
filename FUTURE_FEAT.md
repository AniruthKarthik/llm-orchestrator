# LLM Orchestrator roadmap

This roadmap distinguishes shipped workflow features from proposed extensions and deployment acceptance. [Testing and evidence](docs/testing.md#scope-of-evidence)

## Shipped foundations

| Area | Current behavior |
| --- | --- |
| Workflow graphs | Conditions on prerequisite outputs, any/all joins, and bounded iteration over arrays |
| Recovery | Versioned stage progress and explicit continuation from a saved run definition. Completed tasks and their outputs are inherited |
| Provider resilience | Typed provider failures, bounded retries and eligible fallback among routed agents |
| Context and images | Model-aware prompt budgeting, same-run artifact interpolation and inline PNG/JPEG inputs |
| History and analytics | Recorded attempts, approvals and artifacts, read-only trace/replay, recorded token cost estimates and provider latency |
| CLI | Offline workflow lint and workflow scaffolding |
| CI | Scoped workflow start, idempotency and status polling, with a reproducible test pilot |
| Shared runtime | One fenced executor per PostgreSQL workspace schema, durable schedules and isolated run history |
| Remote work | Registered external workers with typed assignments, deadlines, lease epochs and durable results |
| Media and retrieval | Audio transcription and synthesis, document and video tasks, and source-authorized knowledge retrieval |
| Tools and messaging | Governed model-selected tools, Slack and Discord notifications, and signed event triggers |

## Proposed extensions

| Area | Scope for future work |
| --- | --- |
| Dynamic graph execution | Runtime insertion of tasks or edges and condition-driven repeat loops. Define deterministic plans and replay semantics before introducing runtime mutations |
| Recovery and replay | Choose a task/stage checkpoint for continuation, or execute a selected step again using recorded inputs. Define approval and side-effect behavior before automatically reissuing work |
| Richer inputs and context | Broader relevance-ranked context across run history and new source types. Define access rules, data ownership and retention |
| Agent behavior | Bounded self-refinement and model-driven tool discovery. Define tool authorization and how decisions and calls are recorded |
| Debugging and forecasting | Step-through inspection, editable paused state, pre-run cost forecasting and task-level bottleneck visualization |
| Templates | Scaffolding for agents and embedded workers alongside workflow templates |
| Remote and shared execution | Serverless tasks, a Kubernetes operator and multiple executors per schema. Define per-run ownership and lease recovery for concurrent executors |
| External integrations | Pilot inbound Slack or Discord events with platform-specific identity mapping and authorization |

The [deployment evaluation](docs/r4-deployment-evaluation.md) defines pilot and acceptance criteria for external workers, multi-executor deployment, retrieval and chat. Those choices need a target workload and operating environment.
