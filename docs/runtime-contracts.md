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
| Run | Starts `QUEUED`, then `RUNNING`, then `COMPLETED`, `FAILED` or `CANCELED`. Startup interrupts prior `RUNNING` executions and launches eligible `QUEUED` executions. Queued goals and legacy app runs with unverified ownership are interrupted |
| Task | Starts `PENDING`, becomes `RUNNING` or `SKIPPED`. Gated work can move through `WAITING_FOR_APPROVAL`. Completion, failure and cancellation are terminal states |
| Approval | Begins `PENDING`. The current decision moves once to `APPROVED`, `REJECTED`, or `EXPIRED` |

Workflow `FAIL_FAST` is the default. A workflow-level continue policy keeps independent branches running and still reports required failures. A task-level continue policy tolerates that task's failure for run completion while dependents remain blocked. With a task-level fail-fast policy, its failure stops further work even when the workflow allows independent branches to continue.

## Identity, ordering and writes

- A workflow reservation covers admission and excludes concurrent replacement and deletion. Execution overlap is rejected by default. The FIFO queue policy permits up to eight waiting executions per workflow within the 64-reservation limit per workspace. A generated execution ID is stable across retries with the same idempotency key in the same start/resume scope.
- A queued run owns the workflow/agent snapshot. Resume from a failed, canceled or interrupted run creates a new run tied to its parent. The saved definition guides the continuation even if the editable definition has changed.
- Completed output is committed with its artifact. Worker prerequisite inputs are derived from the current run and are kept separate from the persisted definition. Run artifacts remain isolated even when two workflows reuse the same task ID.
- Instance shutdown cancels requests, active workflow contexts and sockets. Terminal writes have bounded cleanup time. Persistence failures are surfaced and live terminal notifications follow successful durable writes.
- Ordered audit cursors and recent event lists serve distinct access patterns. The global cursor follows stored sequence. Trace pages use a run-local event ID as a cursor. WebSocket events carry stable IDs for deduplicating the browser's merged view.

## Worked dependency example

A feeds B and C, and both feed D. The planner schedules A first, B and C together, then D. If B fails, D is blocked even if C completes. If B is skipped by a branch condition and C completes, D can run when it uses `join: any`. A continuation can reuse A or C if their outputs were committed, using the saved definition of the prior run.

[API reference](api-reference.md) · [Lifecycle scenarios](execution-flows.md) · [Storage map](data-model.md)

## Signed event trigger admission

An authenticated owner or operator enrolls the trigger when saving it. After applying migration 37, review and save existing triggers with the same authenticated API. The original creator field remains available for audit. Disabling an enrolled member's operator privileges prevents new admissions. The executor can recover previously accepted runs from the durable queue.

A successful signed delivery records its queued run, delivery ID, and cursor or subscription changes in a single transaction. The sender can retry a failed admission with the same delivery ID. A duplicate with a recorded run returns HTTP 200 and its original `runId`. Legacy delivery records without a run ID return HTTP 409 and require reconciliation. Triggers created again after deletion receive their own delivery history.

## Schedule admission and polling

Save an existing schedule with an authenticated owner or operator after migration 38 to enroll its automatic execution identity. Saving unchanged cadence preserves its due slot. Manual triggers use the authenticated caller and return the admitted run ID if outcome reconciliation is pending. A transient admission failure leaves the due slot eligible for retry. An admitted slot is tracked by its durable run, and an explicitly skipped slot has a delivery record.

Cadence and the delivery outcome are committed together. A scheduler restart can settle an admitted slot from its run record. Only a successfully completed run can advance the polling cursor. Schedules take the cursor from a single IMAP poll task or from the sole task in a single-task workflow. A delivery from an earlier schedule configuration cannot overwrite the current polling cursor. The scheduler dispatches up to four workflow batches per workspace, with serial processing for each workflow and one owner per schedule. Catch-up considers at most 24 slots per schedule in a pass. Shutdown cancels and joins dispatched batches.

## Published app admission

A published app submission is validated against the authenticated app release. Its run and release ownership commit together after the store confirms that the app revision, token, and release are still current. If the app changes before admission, resubmit against the current release. Recovery interrupts legacy queued runs whose app ownership cannot be verified.

Published releases record the team connectors declared by their template version. Editing a template instance leaves its previous releases bound to the same connections. Runs check the current permissions of those connectors. Recreating a connector or authorizing a new OAuth consent requires republishing. A token refresh preserves the binding when the grant retains its required scopes. The app API keeps binding references private.

Migration 39 enrolls legacy releases backed by connection-free published templates. Releases with missing template history or unproven connection bindings return HTTP 409 on new submissions. An authenticated publisher can publish a new release using a reviewed, pinned template instance. Administrators can identify affected releases through rows with a SQL NULL in `app_releases.connection_bindings`.


### Published app results

The selected run's pinned release decides which outputs, artifact downloads and generated files are available. Set the release's allowed output fields to match the workflow output. For example, approve `report` and `rows` to show a Markdown report followed by a table from this output.

```json
{
  "report": "# Weekly forecast\n\n**Revenue outlook**",
  "rows": [{"region": "West", "total": 42}, {"region": "East", "total": 17}]
}
```

Arrays of records can appear directly in an approved artifact or under `rows`, `table`, `report`, `output`, or `response`. Text in `report` or `markdown`, Markdown artifact types, and text in report views support headings, lists, emphasis and code. HTML, images, and link syntax appear as inert text. Plain text and other JSON remain readable. Expand **More output** to see additional approved fields when an artifact also has a formatted report or table.

A single table preview shows up to 50 rows and 12 columns, with up to 240 characters per cell. Text previews show up to 16,000 characters. Authorized artifact downloads contain the complete filtered JSON. A generated file is available only if the opted-in release exposes its exact handle and the file belongs to that run. The server removes known internal and credential fields from structured output and applies text redaction to report strings.


## Voice admission

A signed voice turn records the delivery, current call state, and requested goal in one transaction. A transient admission error leaves the delivery eligible for retry. A duplicate acknowledged delivery returns its existing duplicate response. Concurrent turns cannot replace the link to a queued or running goal.

Call start and turn events against closed calls return HTTP 409. End, cancel, and handoff take effect before canceling the latest linked goal. A terminal delivery retry can finish cancellation if its earlier response was lost. The caller mapping and line permissions are checked at admission and again before the goal launches. Consent remains required before processing or storing a transcript.

## Declarative tool credentials

Save a credentialed tool definition before enrolling its credential. An owner uses the existing credential route with the agent, tool name, `tool.invoke` action, approved HTTP origin in `scope.destination`, and reviewed tool revision in `scope.actionRevision`. Enrollment commits only while both match the registered tool. An edit or replacement creates a new revision and requires re-enrollment. Credentialed tool requests reject redirects.

Migration 40 adds tool revisions to existing registrations. Legacy encrypted grants have no evidence of a previously approved origin or revision, so they require an authenticated credential save. Before re-enrollment, the tool registry identifies affected credential IDs in its `credentialId` field. The old grants remain unavailable for dispatch until they are enrolled.

## MCP and A2A credentials

Enroll credentials with the existing credential route and the `tool.invoke` action. Supply a task ID as `scope.agentId`, the existing `mcp:<tool>` or `a2a:<workflowId>` scope provider, the reviewed endpoint in `scope.destination`, and the supported protocol version in `scope.actionRevision`. MCP enrollment binds the full endpoint. A2A enrollment binds the base endpoint serving the task routes. Credentialed calls reject redirects, and credentialed MCP calls require the peer to select the enrolled version before invoking the tool. An explicit A2A protocol mismatch after submission stops the run with an uncertain remote outcome.

Legacy MCP and A2A grants without a reviewed endpoint and protocol version require owner re-enrollment. The credentials in a workflow can be identified from its MCP and A2A task `credentialId` inputs.

## IMAP and SMTP credential enrollment

An owner enrolls an `imap_smtp` connector through its existing connect route. Supply a `mailDestinations` object keyed by `imap.poll` or `smtp.send`. Use `imaps://host:port` for IMAP over TLS and `smtps://host:port` or `smtp+starttls://host:port` for SMTP. Plain transports are limited to explicitly configured loopback development connections. OAuth consent stores approved endpoints on the connector and in its sealed credential. Refresh preserves the credential's approved endpoints.

A worker checks the requested host, port, and transport before dialing. Migration 41 leaves legacy connector credentials in place and requires fresh consent with a reviewed destination before mailbox use. Administrators can identify legacy connectors by `provider = 'imap_smtp'` with a SQL NULL in `connector_grants.mail_destinations`.

### Scheduled inbox polling

Use the server’s durable scheduler to poll a mailbox while the service is running. Enroll an `imap_smtp` connector with `imap.read` and a reviewed `imap.poll` destination. Use PostgreSQL to retain deliveries and the cursor across restarts.

Create a workflow with `POST /api/v1/workflows`. Replace the connector and host with the enrolled values.

```json
{
  "id": "inbox-poll",
  "name": "Poll Operations inbox",
  "tasks": [
    {
      "id": "poll-inbox",
      "name": "imap.poll",
      "input": {
        "connectorId": "operations-mail",
        "host": "imap.example.com",
        "port": 993,
        "mailbox": "INBOX",
        "allowedMailboxes": ["INBOX"],
        "maxMessages": 20,
        "saveAttachments": false
      }
    }
  ]
}
```

Create its schedule with `POST /api/v1/schedules` as an operator or owner whose connector grant authorizes the poll.

```json
{
  "id": "operations-inbox-watch",
  "name": "Watch Operations inbox",
  "workflowId": "inbox-poll",
  "kind": "interval",
  "intervalSeconds": 60,
  "timezone": "UTC",
  "enabled": true,
  "missedPolicy": "catch_up_one",
  "overlapPolicy": "skip"
}
```

Inspect `GET /api/v1/schedules/operations-inbox-watch/deliveries` for the run ID and cursor before and after each poll. The scheduler passes the last successful cursor into the next run, and the worker deduplicates mailbox UIDs within each UIDVALIDITY epoch. Downstream tasks can read the poll output and act on newly returned messages. Keep one `imap.poll` task per scheduled workflow so cursor ownership is unambiguous.

## Sandbox execution boundary

A `sandbox.run` task specifies exactly one of `workerId` or `fixtureUrl`. Its `kind` is a task label with the supported values `script` and `browser`.

- A named worker must be registered with action type `sandbox.run`. The server checks the task host allowlist against the worker's registered destinations, creates a durable assignment, and waits for a result within the effective timeout and output limits. The worker deployment owns process, filesystem, memory, and network isolation. [Offline sandbox worker deployment](build-and-deploy.md#offline-sandbox-worker)
- The fixture path sends a bounded HTTP request to an allowlisted HTTPS endpoint. Loopback HTTP requires `allowLoopbackTest`. The server redacts and caps the returned body. The remote fixture owns any execution behind that URL.

Results report `executionMode` as `external_worker` or `http_fixture`. The legacy `isolated` field is false because the server has no runtime isolation attestation for either path. Worker result reconciliation uses the same result shape.

## Gateway completion

An `automation.invoke` HTTP 202 records an uncertain effect and keeps the request correlation in `externalRef`. The existing `callbackUrl` is forwarded to the provider. The server has no automation completion callback route. Confirm the effect through existing operator reconciliation before continuing the workflow.

An `a2a.invoke` task checkpoints the peer task ID and polls within its overall timeout. A continuation resumes a recorded peer task. If admission acknowledgment was lost, it repeats the existing idempotent submission with the same key. A legacy attempt without a matching receipt requires operator investigation before replay.

Social tasks use the existing gateway protocol. Supply an explicit loopback HTTP `baseUrl` for the gateway. Reads use GET `/social/{platform}/{surface}` with `limit` and optional `pageToken`. Writes use POST on that path with the existing `platform`, `surface`, `text`, and optional `replyToId` fields. The capability list describes gateway surfaces. Direct vendor API adapters are unavailable.

## Speech synthesis (`audio.synthesize`) with ElevenLabs

The native `elevenlabs` adapter supports speech synthesis only (`speechSynthesis: true`, `privacy: "standard"`, `accountType: "api_key"`). It is excluded from unqualified text routing, goal planning, audio transcription, fallback chains without `speech_synthesis`, and `local_only` policies (even with a custom endpoint).

- Tasks using an ElevenLabs connection must provide an explicit `voice` ID matching `^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$` (there is no default voice), text up to 4,096 UTF-8 characters, and `format: "mp3"` (or omitted, which defaults to `mp3`).
- Optional `speed` must be between `0.7` and `1.2` when set.
- Requests authenticate via `xi-api-key`, request `output_format=mp3_44100_128`, refuse redirects, validate the response media type and MP3 header, and cap audio payloads at `8 MiB`.
- Provider rejections fail as `ErrNotApplied` with the credential redacted and release budget reservations. Accepted responses with invalid or oversized audio record an uncertain effect for reconciliation while settling conservative audio estimates. No OpenAI-style token usage is inferred from provider character or credit counters.
