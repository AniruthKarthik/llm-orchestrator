# Workflow executor

## Admission and configuration

`Reserve` serializes execution and definition mutation for a workflow. A reservation saves the queued run and its immutable workflow/agent definition before the API sends 202. The executor supports workers, agents, middleware, plugins, routers and a configurable attempt concurrency limit. Admission (`internal/executor/admission.go`) · Run preparation (`internal/executor/runs.go`)

## Execution flow

1. Validate the definition and build sorted DAG stages. Start the durable run and its workflow projection.
2. Workers take bounded stage tasks. Prerequisite checks skip blocked tasks. Conditions and joins control branch paths.
3. If a task needs approval, persist the decision request and wait for a scoped response. Running attempts acquire the shared semaphore and release it when active work ends.
4. Run the handler with task middleware. Retry transient work according to policy, provider hints and the attempt budget. Bounded iteration processes the items in order and records item attempts.
5. Persist terminal task state and its artifact together on success. Completed stages write compact progress checkpoints. Publish live events after durable transitions.
6. Finish the run and any unfinished tasks. Required failures fail the workflow. Independent work can continue according to the policy.

Executor implementation (`internal/executor/executor.go`) · Graph options (`internal/executor/graph_options.go`) · Approval flow (`internal/executor/approval.go`)

## Continuation and shutdown

A continuation uses the selected run's saved definition and imports completed outputs. It asks again for unfinished approvals and can retry unfinished iteration work. Shutdown stops admission, cancels reserved runs, and waits on the executor's drain signal. Terminal writes use independent time-bounded contexts. Run continuation (`internal/executor/runs.go`) · Admission lifecycle (`internal/executor/admission.go`)
