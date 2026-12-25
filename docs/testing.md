# Testing reference

## Commands and tools

| Check | Command or setup |
| --- | --- |
| Go race suite | `make test` |
| PostgreSQL integration | Set `TEST_DB_URL` to a disposable database with schema creation and drop permission, then run `make test` |
| Startup and health | `make smoke` |
| Go lint and dependencies | With golangci-lint v2.16.0 on PATH, run `make lint`, `go vet ./...`, `go mod tidy -diff` and `go mod verify` |
| Forced restart and restore | Set `TEST_DEPLOYMENT_DRILL=1` and `TEST_DB_URL`, then run `go test -race -count=1 -run '^TestDeploymentCrashAndRestore$' ./cmd/server`. Use a disposable PostgreSQL instance and a role that can create and drop test databases. Put `pg_dump`, `pg_restore`, and `psql` on PATH |
| Required native media checks | `make test-media` requires Poppler, FFmpeg and Tesseract with English data. Install a font such as DejaVu for FFmpeg's image OCR fixture |
| UI lint, event tests and build | In `ui`, run `npm ci`, `npm run lint`, `node --test tests/*.test.mjs`, and `npm run build` |
| Planning and prompt benchmarks | Go benchmarks in the DAG, agents and core packages provide deep/wide, multilingual prompt and artifact lookup measurements |

CI runs Go with PostgreSQL 16 and 17, plus dedicated jobs for Go lint and module verification, forced restart and restore, and required native media and image checks. A separate Node 22 job runs UI verification. A configured integration endpoint that cannot connect or migrate fails the suite. [CI workflow](../.github/workflows/ci.yml)

## What the tests establish

- Workflow/core and DAG tests cover graph readiness, validation, deterministic stages, artifacts, options and checkpoints.
- Executor tests cover wide stages, concurrency, branch and failure policies, approvals, continuation, timeout and retry budgets.
- API tests cover session/CSRF, scoped triggers, run history, cancellation, trace analytics, live overflow recovery and shutdown.
- Provider adapter tests use fake HTTP servers for all four providers, including authentication failures, throttling, malformed or empty responses, timeouts and cancellation.
- Storage tests check snapshot isolation, PostgreSQL migrations through version 46, durable transitions, query plans, event pages and a read blocked by a table lock.
- The UI event tests exercise filtering, deduplication and deterministic merging. The recorded local Chromium smoke also covered search and pagination across 51 workflows, authenticated execution, approval/rejection, reconnect and CLI replay after server restart.

## Scope of evidence

The December 22 backend hardening run passed the Go race suite, including forced recovery and restore, on disposable PostgreSQL 16.11 and 17.7. Startup smoke verified fail-closed database initialization, explicit development fallback and scoped trigger configuration. The Node 22 UI lint, tests, build and all three Chromium suites passed with local fixtures. The production image passed native media tool checks as its unprivileged user. These checks cover local workloads and simulated providers. [Deployment acceptance criteria](r4-deployment-evaluation.md)

## Markdown-only retrieval checks

Use these questions to check whether an agent can reason about the project without opening a source file. Each answer should include the relevant condition and observable result.

| Question | Expected answer from the guides |
| --- | --- |
| The browser clicked Run, received 202 and closed. What happened before the response, and what happens later? | The handler validated the saved definition and persisted a queued run with its own identity, then began background execution under server lifecycle context. Closing the request after acceptance does not cancel the run. [Start and admission](execution-flows.md#start-admit-and-execute-a-run) |
| Does an idempotency key identify one run globally? | The key is scoped by operation and resource. Administrator start and scoped CI start differ. Resume is scoped to the parent run. [Start and admission](execution-flows.md#start-admit-and-execute-a-run) |
| Which work happens if a branch is conditionally skipped, another succeeds, and the join is any? | The join can run if the remaining gates are satisfied. A failed or canceled prerequisite blocks it. Runtime eligibility follows the planned dependency stage. [Inside one task](execution-flows.md#what-runs-inside-one-task) |
| What does an approval retry change? | Once a matching pending approval is consumed, further decisions conflict. A resumed task issues a new ID and does not accept the parent's. [Approval and resume](execution-flows.md#approval-cancellation-and-resume) |
| Will resuming after editing W replace the current workflow state? | Only if the current workflow still points to the parent run. An edit or newer run can leave the continuation unprojected. Its saved definition and new run ID remain available in history. [Approval and resume](execution-flows.md#approval-cancellation-and-resume) |
| How can a run record usage even if an output schema fails? | The provider call emits usage after successful generation, before executor middleware validates the output. [Provider call path](modules/providers.md#one-provider-call-and-its-failure-paths) |
| Why can a scoped event poll return no events and a higher cursor? | With no further matching events in the page, the cursor advances to the global high-water mark. Later requests start after that committed position. [Sequence and cursor recovery](modules/storage.md#sequence-and-cursor-recovery) |
| What happens if the run-history cursor came from a different workflow? | The API returns 404 for that cursor under the incompatible filter. Use the last returned run ID with the same filter. [Pagination cases](api-reference.md#pagination-and-compatibility-cases) |
| Where do the metrics and execution history views get token data? | Global counters come from stored, deduplicated usage and durable PostgreSQL rollups. Run analytics are computed from the selected run's usage events when loading initial trace metadata. [Storage](modules/storage.md#sequence-and-cursor-recovery) · [API](api-reference.md#which-handler-is-called) |
| Which components matter if a new task field should survive resume? | Definition parsers and handlers, domain validation, record conversion, stores and snapshot compatibility, plus UI serialization and round-trip and resume tests. [Change impact](change-impact.md) |

These checks cover representative architecture, implementation and recovery questions. Live provider accounts and production environments require their own evidence. A claim about exact source syntax, unlisted inputs, or a behavior not established by the snapshot should be marked unknown until verified.

## Operation coverage and answering new questions

The [operation map](operation-map.md) is checked against the registered REST and WebSocket routes, browser routes and named CLI subcommands. Background work and embedded extension points are mapped separately. This checks that an entry point has a place to start. The call trace, contracts and storage sections supply the behavior needed to answer variations.

A Markdown-only review exercised combinations across guides. For example, the registry and metrics descriptions together explain why metrics can retain a prior model list after discovery fails. The CORS and session sections together explain why a successful preflight does not make a foreign-origin cookie write valid. The API scope and cursor sections distinguish a workflow-mismatched run-list cursor from a workflow-mismatched artifact query. The extension contracts distinguish registering a tool or observer from granting tool permission or dispatching a tool call. These were documentation checks. No service or browser suite was rerun for this refresh.


## Reproduce the browser smoke test

From `ui/`, run `npm ci`, `npm run build`, `npx playwright-core install chromium`, and `npm run test:browser`. The smoke test starts the real server entry point on a temporary loopback port with an in-memory store and a build-tagged fake provider. It verifies browser login, workflow creation and execution, reconnection on reload, approval and rejection, usage display, and historical artifacts for two workflows that share a task ID. CI installs Chromium with its system dependencies. Set `PLAYWRIGHT_CHROMIUM_EXECUTABLE` to use an existing Chromium binary for a local run.

Run `npm run test:browser:u01` for the operator workflow and `npm run test:browser:u03` for published apps. The browser suites use in-memory storage. Use the Go integration suite and deployment drill for PostgreSQL persistence, schema upgrades and restart behavior.
