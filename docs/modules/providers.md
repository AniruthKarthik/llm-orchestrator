# Provider abstraction and adapters

## Shared contract

`providers.Provider` exposes `Name`, `Capabilities`, `ListModels` and `Generate`. Requests carry model, normalized role/content messages, optional images, generation settings and metadata. Responses use shared content and usage fields. The registry snapshots entries before remote calls, refreshes catalogs concurrently with bounded timeouts, caches success, and exposes failures per provider. Metrics reads its cached view. Interface (`internal/providers/provider.go`) · Types (`internal/providers/types.go`) · Registry (`internal/providers/registry.go`)

## Adapter behavior

| Adapter | Mapping |
| --- | --- |
| Anthropic (`internal/providers/anthropic`) | Messages endpoint with a separate system prompt, content blocks and input/output usage. Zero max tokens defaults to 1,024 |
| Gemini (`internal/providers/gemini`) | Model generation endpoint with a system instruction, assistant mapped to `model`, and candidate/usage metadata |
| Groq (`internal/providers/groq`) | OpenAI-style chat completions and prompt/completion/total usage |
| OpenAI (`internal/providers/openai`) | Chat completions with normalized messages, optional images and model usage |

All four validate text results. Typed errors separate canceled calls, configuration failures, throttling, transient failures and invalid responses. HTTP 429, 408 and 5xx can be eligible for retry, and `Retry-After` is bounded. A client transport timeout can be transient. Streaming is outside the active provider contract. Error classification (`internal/providers/errors.go`)

## Tests

Each adapter has fake-HTTP cases for successful mapping and usage, malformed or empty results, credentials rejected with 401, 429, 5xx, timeout and cancellation. Registry tests cover caching and concurrent discovery. Shared test matrix (`internal/providers/providertest/generate.go`) · Registry tests (`internal/providers/registry_test.go`)

## One provider call and its failure paths

1. `Executor.taskHandler` picks an explicit agent, a configured provider/model, or another eligible worker/agent route. `executeWithRetry` supplies attempt-local input and a context carrying the task deadline and per-item provider-call budget.
2. `AgentExecutor.Execute` finds the agent and provider. It uses a fixed view of prior-stage artifacts for this workflow and run. `prepareRequest` validates media capability and budgets text before calling the adapter.
3. The adapter maps the common request to its provider-specific format, calls the shared HTTP client with its credential and context, checks the HTTP status, decodes the response and validates that there is usable text. Timeout or cancellation propagates back through the call.
4. On successful generation the agent emits `TASK_TOKEN_USAGE` with run/workflow/task identity and provider, model, token counts, attempt, optional iteration, and provider latency. This happens before result schema validation. Recorded usage can increase even if a later output validation or storage error makes the task fail.
5. The agent parses an output object when possible, including a fenced JSON payload. Plain text goes to the response/output fields. Output validation runs in task middleware. An invalid response from the provider and an output schema failure have different origins and can take different retry paths.
6. Before the next attempt, the executor combines policy delay with any provider retry hint. Delays are capped at one minute, and delay and attempts honor cancellation. The agent can fallback only for throttled/transient errors, with up to two fallback candidates in an attempt. The task can make at most `maxRetries + 1` attempts per item, and the total provider-call budget across them is `maxRetries + 3`. The ordinary worker retry path can retry unclassified errors. It does not perform provider fallback.

| Provider family | Generation resource and auth | Normalized result |
| --- | --- | --- |
| OpenAI | `/v1/chat/completions`, Bearer | First choice message, finish reason and usage |
| Groq | `/openai/v1/chat/completions`, Bearer | First choice message and usage |
| Anthropic | `/v1/messages`, `x-api-key` and `anthropic-version` | Text content blocks, stop reason and input/output usage |
| Gemini | `/v1beta/models/{model}:generateContent`, `x-goog-api-key` | First candidate and first part, candidate finish reason and usage metadata |

Catalog lookup is separate from generation. A provider entry shares an in-flight discovery refresh across callers. The shared discovery wait is three seconds. Successful results are fresh for one minute and failures retry after five seconds. Catalog polls can surface per-provider failures and metrics reads cached information without starting another request. Runtime evidence for account-specific behavior still depends on that account and provider.

## What fits in a prompt?

The request assembler starts with the model's default window and applies optional positive overrides. The default output maximum is the smaller of 1,024 and one quarter of the window. It reserves 32 for message overhead and 2,048 per image, treats one UTF-8 byte as one conservative text token, and caps local context text at 128 KiB. A system prompt that consumes the remaining text budget fails preparation. An absent task prompt falls back to task name and description.

The assembler retains space for dependency context when there are artifacts or iteration inputs. It interpolates the user message using task IDs, unique artifact name aliases, or iteration placeholders. It then uses the remaining budget in this order: iteration item, direct dependency output in dependency order, and other prior-stage artifacts. Truncation stays on a valid UTF-8 boundary and can append a truncation notice. The current stage cannot consume sibling outputs as prior-stage context.

[Full task call path](../execution-flows.md#what-runs-inside-one-task) · [Agent module](agents.md)

## Catalog refresh and failure

`handleListProviders → providers.List → catalogSnapshot` copies the currently registered entries and sorts them by provider name before the handler starts or waits for refreshes. Each expired entry starts one refresh goroutine regardless of concurrent callers. The request waits up to three seconds for the combined result. Discovery itself also has a three-second bound. A request timing out on a still-pending entry can receive a timeout annotation.

A successful discovery replaces the cached model list and keeps it fresh for one minute. On discovery failure the registry retains an earlier successful list, if present, reports a catalog error and waits five seconds before another refresh can start. Without prior success the list can be empty. Registering a provider under the same name resets that entry. Metrics uses `CachedCatalog`, so a metrics refresh does not schedule a discovery run. Generated task execution uses its selected provider/model, independent of the catalog being warm.
