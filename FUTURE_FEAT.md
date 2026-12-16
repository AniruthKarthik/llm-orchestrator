# LLM Orchestrator roadmap

The implementation plan tracks the completed stabilization and architecture work. This roadmap records the next design decisions and extensions. [Implementation plan](plan.md)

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

## Proposed extensions

| Area | Scope for future work |
| --- | --- |
| Dynamic graph execution | Runtime insertion of tasks or edges and condition-driven repeat loops. Define deterministic plans and replay semantics before introducing runtime mutations |
| Recovery and replay | Choose a task/stage checkpoint for continuation, or execute a selected step again using recorded inputs. Define approval and side-effect behavior before automatically reissuing work |
| Richer inputs and context | Audio input and output, approved retrieval corpora, and relevance-ranked context across run history. Define access rules, data ownership and retention |
| Agent behavior | Bounded self-refinement and model-driven tool discovery. Define tool authorization and how decisions and calls are recorded |
| Debugging and forecasting | Step-through inspection, editable paused state, pre-run cost forecasting and task-level bottleneck visualization |
| Templates | Scaffolding for agents and embedded workers alongside workflow templates |
| Remote and shared execution | Remote workers, distributed leases, serverless tasks and a Kubernetes operator. Establish isolation, fencing and durable ownership before enabling multiple executors per schema |
| External integrations | Evaluate Slack or Discord triggers and approval notifications after choosing an identity and authorization model for each platform |

The [deployment evaluation](docs/r4-deployment-evaluation.md) defines pilot and acceptance criteria for external workers, multi-executor deployment, retrieval and chat. Those choices need a target workload and operating environment.
