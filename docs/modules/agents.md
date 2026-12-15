# Agent module

## Registry and execution

`Agent` holds identity, role, provider, model, system prompt, tool names, configuration, and optional embedded memory. `AgentRegistry` stores agents by ID. Definition admission snapshots configured and routing agents for each run. A task with an explicit agent ID resolves that agent, and a task with its own provider and model can construct an agent from those fields. Agent registry (`internal/agents/agents.go`) · Run snapshot (`internal/executor/runs.go`)

## Prompt assembly

`prepareRequest` uses same-run artifacts, direct prerequisite outputs, task prompt and system instructions. It uses a conservative UTF-8 byte estimate within the configured model window, with separate reserves for output and images. Task IDs take precedence over unique name aliases. Only referenced interpolation keys are built. Iterations can use `{{item}}`, `{{item.field}}`, and `{{index}}`. PNG/JPEG images travel with the user message for providers that accept them. Request assembly (`internal/agents/request.go`) · Options (`internal/core/execution_options.go`)

## Output and accounting

Successful generation records provider/model token usage and latency with the workflow, run, task, attempt, and optional iteration identity. JSON object output merges into the result. Plain text populates `response` and `output`. The response field can be stringified when requested by the output schema. Agent execution sends model requests, while in-process workers and plugins may use the execution context for tool or memory operations. Agent executor (`internal/agents/agents.go`)

Coverage includes stub provider execution and a multilingual budget test with an inline image. Agent tests (`internal/agents/agents_test.go`) · Prompt tests and benchmarks (`internal/agents/request_test.go`)
