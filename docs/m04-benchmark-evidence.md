# M04 Benchmark Workflows & Enterprise Failure Evidence

Date: 2026-12-21  
Branch: `enterprise/todo-implementation`  
Suite: [benchmark_m04_test.go](../internal/api/benchmark_m04_test.go) (`TestM04BenchmarkWorkflowsAndEnterpriseFailureMatrix`)

## Verified Workload & Measured Latencies

Run locally with `go test -race -v -run TestM04BenchmarkWorkflowsAndEnterpriseFailureMatrix ./internal/api` against two isolated workspace runtimes (`alpha`, `beta`) using memory stores, encrypted vaults, and loopback HTTP fixtures for Google Sheets, Slack, and local OpenAI-compatible inference/decision endpoints.

- **Measured flows**: 4 end-to-end benchmark flows (operator goal delegation, external A2A task, scheduled Sheets -> Markdown -> PDF report, and decision classifier published as a scoped app)
- **Total test runtime**: `0.17s` (with `-race`)
- **Flow latency**: `p50 = 16.95 ms`, `p95 = 18.21 ms` (in-process memory store + loopback fixtures)
- **Reference target (fixture CI)**: `p95 < 500 ms` per flow (met)
- **Reference target (PostgreSQL load drill in F09)**: `TestEnterpriseLoadAndRestartDrill` in [deployment_drill_test.go](../cmd/server/deployment_drill_test.go) previously recorded `p95 = 333 ms` across 12 concurrent runs on 2 real PostgreSQL 17 schemas (v22).

## Scenario Verification Matrix

| Scenario | Verified behavior | Result |
| --- | --- | --- |
| Operator goal delegation | `POST /api/v1/goals` discovered 2 published specialists (`finance`, `ops`) with no manual assignment, executed, and recorded handoffs | Pass |
| External A2A invocation | `POST /api/v1/a2a/tasks` (`protocolVersion: 0.2.0`) executed workflow and completed | Pass |
| Scoped K04 corpus | Restricted `Q4 Reporting SOP` returned for authorized `alice`/`operator`, excluded for `reader` | Pass |
| Scheduled multi-source report | `sheets.read` -> `file.create` (Markdown) -> `document.convert` (real `%PDF-1.4`) triggered via `POST /api/v1/schedules/{id}/trigger` completed | Pass |
| Reviewed Slack delivery | Denied approval produced `0` Slack posts; approved run produced exactly `1` Slack post | Pass |
| Decision classification & U03 app | `decision.classify` (closed-set enum) published behind pinned U02 template & U03 app; app token received `403` on `/api/v1/workflows` and `/api/v1/session` and served filtered `"invoice"` result | Pass |
| Voice consent & handoff | Signed `POST /api/v1/channels/voice/webhook` returned `CONSENT_REQUIRED` without consent, `HANDOFF_REQUESTED` on escalation phrase, and `duplicate` on replay | Pass |
| Two-tenant isolation | Tenant `beta` saw none of `alpha`'s workflows, knowledge documents, voice sessions, or published apps despite identical `shared-wf` ID | Pass |
| Duplicate K03 trigger | Replayed signed `deliveryId` returned `duplicate` without double execution | Pass |
| Credential revocation | Deleted vault credential failed closed with zero secret leakage | Pass |
| Offline `local_only` outage | HTTP `500` on loopback local endpoint executed `1` attempt and failed with zero cloud fallback egress | Pass |
| Budget enforcement | Active `maxSpendUsdMicros` / `maxTokensPerDay` rejected unpriced call pre-dispatch (`0` provider calls) | Pass |
| Restart recovery | `InterruptRuns` transitioned `RUNNING` -> `INTERRUPTED` while preserving `QUEUED` run | Pass |

## External & Production Acceptance Boundaries

- **PostgreSQL 17 migrations `000001`–`000036` & live `owner_epoch` fencing**: Verified on 2026-12-21 against disposable `postgres:17-alpine` — `TEST_DB_URL=... go test -race -count=1 ./cmd/... ./internal/...` passed across all 17 packages (including `TestEnterpriseLoadAndRestartDrill`, `TestEnterpriseTablesSurvivePostgresCloseReopenAndIsolateSchemas`, `TestBudgetConcurrentEnforcement/postgres`, and migration `36:clean`), and custom-format `pg_dump`/`pg_restore` drill verified `36:clean` and matching row counts across all 34 tables.
- **Live third-party vendor accounts**: Google Workspace OAuth, Slack, Discord, WhatsApp Business, IMAP/SMTP, CRM/finance feeds, social platforms, OpenAI STT/TTS/image billing, and telephony webhooks were tested against loopback HTTP contract fixtures rather than live vendor accounts.
- **Scope of the December 21 snapshot**: This evidence did not cover live vendor, OIDC or telephony acceptance, or production load and disaster recovery. See the [current verification guide](testing.md#scope-of-evidence) and [deployment evaluation](r4-deployment-evaluation.md) for later fixture coverage and deployment criteria.
- **Browser smoke checks**: Passed on 2026-12-21 — `npm --prefix ui run test:browser` (`workflow.mjs`), `test:browser:u01` (`u01-operator.mjs`), and `test:browser:u03` (`u03-app.mjs`) all passed against the latest build in Chromium.
