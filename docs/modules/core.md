# Core domain package

| File | Responsibility |
| --- | --- |
| `task.go` (`internal/core/task.go`) | Task identity, input/output, dependencies, state machine, failure policy, retry, timeout, output schema, approvals and lock-protected snapshots |
| `workflow.go` (`internal/core/workflow.go`) | Graph membership, readiness helpers, status and metadata snapshots, execution reset |
| `execution_options.go` (`internal/core/execution_options.go`) | Conditional branches, joins, iteration paths and caps, context budgets and validated image inputs |
| `artifact.go` (`internal/core/artifact.go`) | Artifact identity and indexed stage views by workflow and run |
| `checkpoint.go` (`internal/core/checkpoint.go`) | Definition-bound checkpoint encoding, validation, and compatibility with full legacy snapshots |
| `memory.go` (`internal/core/memory.go`) and `tool.go` (`internal/core/tool.go`) | Local memory and tool extension contracts |
| `retry.go` (`internal/core/retry.go`) | Failure policy and immediate, fixed or exponential retry delay calculation |
| `utils.go` (`internal/core/utils.go`) | Random identifiers and copying of supported payload values |

## Task and workflow state

Tasks can be pending, running, waiting for approval, completed, failed, skipped, or canceled. Output validation supports `string`, `int`, `bool`, and `map`. Fractional JSON numbers fail an integer schema. The graph validator rejects unsupported schema names. Workflow status describes its current projection. The durable run record separately distinguishes queued, running, terminal, and interrupted states. Task code (`internal/core/task.go`) · Definition validation (`internal/dag/definition.go`) · Run model (`internal/store/runs.go`)

## Artifacts and checkpoints

The current run checkpoint format carries progress and a definition signature, while task state and outputs are stored with the run. Resume validates the saved definition and reuses completed results. Earlier full snapshots remain readable subject to version and identity validation. A stage view keeps prior artifact membership stable while the current stage runs. Checkpoint (`internal/core/checkpoint.go`) · Artifact registry (`internal/core/artifact.go`)
