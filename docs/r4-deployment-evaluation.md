# R4 deployment and integration evaluation

The disposable local pilot passed against PostgreSQL 16 using a fake provider. A workflow-scoped credential started one approved test workflow, got the same run ID on duplicate delivery, and polled it to completion. Cross-workflow starts and detail reads returned HTTP 403. The pilot exited unsuccessfully on terminal failure and on a polling deadline. External workers, shared deployment, retrieval, and chat remain at evaluation by request. [Trigger configuration](../README.md#scoped-workflow-triggers-for-ci)

Run the same checks against an owned workflow with [the pilot script](../scripts/ci-workflow-pilot.py). Set `WORKFLOW_TRIGGER_KEY` in the job environment. Pass the server origin, the approved workflow ID, a different workflow ID for the denial check, and a stable delivery ID. The approved workflow must complete without operator intervention.

```bash
python3 scripts/ci-workflow-pilot.py --url http://127.0.0.1:8080 \
  --workflow ci-smoke --other-workflow ci-scope-check --delivery local-pilot-001
```

| Option | Decision and exit criteria |
| --- | --- |
| CI trigger | Pilot first with a workflow that uses a fake or sandbox provider and completes without manual approval. Use a protected job, its secret store, a stable invocation ID, and a bounded polling deadline. Accept the pilot once repeated delivery returns the same run, the job fails on terminal failure or timeout, and its credential cannot access a different workflow or read execution details. [GitHub Actions secure use reference](https://docs.github.com/en/actions/reference/security/secure-use) |
| External workers | Start with one fixed, typed task and an owned worker when a workload needs a separate runtime. Require the dispatch, isolation, and retry contract below before accepting remote results. |
| Shared deployment | Consider one executor for a trusted team after choosing an identity provider, defining operator and workflow roles, and assigning responsibility for secret rotation, data retention, backups, and recovery. Use multiple executors only after the lease and fencing checks below pass. Evaluate a Kubernetes operator or serverless execution once deployment constraints and operating data justify either. |
| Retrieval | Pilot one approved, access-controlled corpus with source and document revision in the result. Test access at query time, deletion, bounded result size, and auditability. Treat retrieved text as data and keep tool permissions in the executor. |
| Chat | Consider an inbound trigger only after choosing a chat platform and mapping verified identities to permitted workflows. Require delivery deduplication and keep prompts, artifacts, and detailed failures out of chat responses. Define separate authorization for outbound notifications before enabling them. |

## Remote worker contract

Today the executor reserves workflows in the current process and resolves worker factories from an in-process registry. Preserve that execution path for local runs. Add a versioned remote transport only after choosing a workload with a defined input and output schema. [Workflow admission](../internal/executor/admission.go#L32) · [Worker interface](../internal/executor/worker.go#L12)

1. Dispatch a typed, immutable request with the authorization scope, workflow and run IDs, task and iteration IDs, attempt number, opaque dispatch ID, payload digest, and deadline. Give the worker credentials limited to claiming, renewing, and reporting its assignment. Bind completion to the dispatch digest and current assignment.
2. Run a registered worker in an unprivileged environment with a resource limit, isolated scratch space, restricted network egress, and a deadline. Keep the orchestrator database and provider credentials outside the worker. Accept the registered task type and validated input fields. Workflows select a registered worker and its typed inputs.
3. Use a logical operation key that survives transport retries. Deduplicate completion by assignment and payload digest. Commit the result, task state, and audit record together. Require explicit policy before a continuation reuses a logical operation key or repeats an operation with an uncertain outcome.
4. Verify duplicate delivery, conflicting results, expired credentials, cancellation, and worker loss before and after output commit. Require a worker with a known side effect to demonstrate one effect under repeated delivery, or show that an uncertain result suspends the run for operator review.

## Multiple executors on one store

The current server acquires a session-level advisory lock for its schema before marking unfinished runs interrupted. Session-level locks end with their database session. The writes today carry no ownership generation, so startup exclusion alone cannot reject a stale executor's writes after its lock session ends. Run one executor per schema until acquisition, fencing, and reconciliation are implemented together. [Server startup](../cmd/server/main.go#L73) · [PostgreSQL ownership code](../internal/store/postgres_runs.go#L439) · [PostgreSQL advisory locks](https://www.postgresql.org/docs/16/explicit-locking.html#ADVISORY-LOCKS)

1. Store an owner, expiry, and monotonically increasing generation for each active run. Claim and renew leases atomically using PostgreSQL's clock. On renewal failure, stop scheduling new work. Make the expiration policy explicit for approval waits and long provider calls.
2. Require the current generation in the transactions that commit task states, results, checkpoints, approvals, audit records, and terminal run status. Publish from committed transitions. Restrict reconciliation to expired or unowned runs and preserve the interrupted outcome for uncertain billable or side-effecting work.
3. Test two independent executors racing for one run, process death before and after commit, expiry under clock skew, and a stale executor or worker reporting after a new owner takes over. Check that expired ownership cannot publish a second result and that restart and explicit continuation preserve earlier outputs.
