# LLM Orchestrator knowledge base

This directory describes the project at `18c17dd`. It is designed to be copied and read by an AI agent or human without access to the repository. Paths and identifiers cited in the guides are provenance and a map for future work. The project’s architecture, contracts, procedures and evidence are explained in these Markdown files.

## Reading order

1. Start with the [overview](overview.md), [architecture diagram](architecture.md), and [glossary](glossary.md).
2. Read the [runtime contracts](runtime-contracts.md), [data model](data-model.md), and [execution flows](execution-flows.md) to trace workflow admission and execution.
3. Use the [API reference](api-reference.md), [security](security.md) and [operations guide](operations.md) for client behavior and deployment.
4. Consult the component guides for implementation roles, the [FAQ](faq.md) for focused answers, and the [change-impact map](change-impact.md) when diagnosing or modifying behavior.
5. Reuse [prompt.md](prompt.md) to generate a similar documentation set for another project.

## Trace an operation

Start with the [operation map](operation-map.md) for an unfamiliar action. It indexes entry points, handoffs and relevant contracts across all supported surfaces. The questions below are examples of where to start.

| Question | Start here |
| --- | --- |
| What happens after Save, Run or Resume? | [Execution call traces](execution-flows.md) |
| Does this write update the current workflow or only its recorded run? | [Storage ownership and transactions](modules/storage.md#transaction-and-ownership-rules) |
| Which steps happen before an HTTP response and what does a retry do? | [Start/admission trace](execution-flows.md#start-admit-and-execute-a-run) and [API reference](api-reference.md) |
| How is an input field validated, or when can a dependency be skipped? | [Runtime contracts](runtime-contracts.md) and [Inside one task](execution-flows.md#what-runs-inside-one-task) |
| How does a model request get assembled, retried and counted? | [Provider execution](modules/providers.md#one-provider-call-and-its-failure-paths) |
| Which state is the browser showing, and how does it recover missed updates? | [Browser state ownership](modules/frontend-foundation.md#which-page-reads-which-state) |
| Which layers and tests would change together? | [Change impact](change-impact.md) |

## Project guides

- [overview.md](overview.md) — Purpose, users, stack and entry points.
- [architecture.md](architecture.md) — System map, dependency boundaries and extension points.
- [directory-map.md](directory-map.md) — Directory responsibilities.
- [data-model.md](data-model.md) — Records, identity and persistence semantics.
- [runtime-contracts.md](runtime-contracts.md) — Definition fields, options, limits, states and invariants.
- [execution-flows.md](execution-flows.md) — Startup, admission, scheduling, approvals, recovery and CLI flows.
- [operation-map.md](operation-map.md) — Systematic map of public, browser, CLI, background and deployment operations.
- [api-reference.md](api-reference.md) — REST and WebSocket contracts, filters, cursors and error behavior.
- [configuration.md](configuration.md) — Configuration knobs, defaults and consumers.
- [security.md](security.md) — Access, credential scope, request boundaries and side effects.
- [operations.md](operations.md) — Local use, troubleshooting, migration recovery and scoped CI operation.
- [build-and-deploy.md](build-and-deploy.md) — Builds, containers, CI and operational constraints.
- [concurrency-and-performance.md](concurrency-and-performance.md) — Worker admission, bounded delivery, backfill and measurements.
- [error-handling-and-logging.md](error-handling-and-logging.md) — Error categories, observability and terminal writes.
- [dependencies.md](dependencies.md) — Declared runtime and build dependencies.
- [technical-concepts.md](technical-concepts.md) — Patterns and their concrete operation in the project.
- [design-decisions.md](design-decisions.md) — Observable choices and trade-offs.
- [testing.md](testing.md) — Verification commands, coverage and evidence.
- [change-impact.md](change-impact.md) — Change ownership, dependent layers, and debugging paths.
- [glossary.md](glossary.md) — Project vocabulary and identities.
- [faq.md](faq.md) — Sixty questions answerable from the knowledge base.
- [prompt.md](prompt.md) — Reusable generation prompt for projects in any domain.

- [Deployment evaluation](r4-deployment-evaluation.md) — Scoped CI pilot and gates for remote workers and multi-executor deployments.
- [Agent infrastructure extensions](agent-infrastructure.md) — Decision backends, MCP registry, boss planner, hybrid RAG, `MAX_FILE_BYTES`, and provider aliases (migrations `000043`–`000046`).
- [External MCP servers](mcp-servers.md) — 5-minute setup and security constraints for `http`, `streamable_http`, `sse`, and `stdio` MCP servers.

## Evidence and scope

The handoff was checked against the merge, tracked source and configuration, and the recorded release verification. See [Testing](testing.md) for commands, results and the limits of the existing verification.

## Component guides

- [Agent module](modules/agents.md)
- [HTTP API server](modules/api.md)
- [Executable entry points](modules/commands.md)
- [Core and DAG tests](modules/core-dag-tests.md)
- [Core domain package](modules/core.md)
- [Executor support types and policies](modules/executor-primitives.md)
- [Workflow executor](modules/executor.md)
- [Frontend components and layout](modules/frontend-components.md)
- [Frontend build and tooling](modules/frontend-config.md)
- [Frontend foundation](modules/frontend-foundation.md)
- [Frontend pages](modules/frontend-pages.md)
- [PostgreSQL migration history](modules/migrations.md)
- [Planning, DSL, events and configuration](modules/planning-events-config.md)
- [Checked-in project documents](modules/project-documents.md)
- [Provider abstraction and adapters](modules/providers.md)
- [Repository configuration and build files](modules/repository-config.md)
- [Services and observability](modules/services-observability.md)
- [Persistence module](modules/storage.md)
- [Workflow builder page](modules/workflow-builder.md)
