# Configuration reference

The server loads dotenv before configuring structured logging. Existing environment variables take precedence over values in `.env`. The example leaves database and provider credentials empty. Configuration loader (`internal/config/config.go`) · Environment template (`.env.example`)

| Name | Default and effect |
| --- | --- |
| `SERVER_HOST`, `SERVER_PORT` | `127.0.0.1` and `:8080` for a local binary. Container setup selects a listener suitable for the container network |
| `DATABASE_URL` | Empty selects memory storage |
| `ALLOW_MEMORY_FALLBACK` | `true` permits memory mode after a PostgreSQL initialization failure in single-workspace development for the `default` workspace. Schema binding and execution ownership errors stop startup |
| `MIGRATIONS_PATH` | `migrations` |
| `LOG_LEVEL` | Info unless set to `debug` |
| `API_KEY` | Empty disables API authentication. When set, enables administrator header authentication and browser login |
| `ALLOWED_ORIGIN` | Defaults to `*` for REST CORS. WebSocket upgrades allow same-origin and one explicitly configured foreign origin |
| `ENABLE_COMPOSE_EDITING` | Only `true` with `API_KEY` registers the compose editing routes |
| `WORKFLOW_TRIGGER_KEYS_JSON` | Optional JSON object mapping allowed workflow IDs to unique scoped credentials. Requires `API_KEY` |
| `GROQ_API_KEY`, `OPENAI_API_KEY`, `ANTHROPIC_API_KEY`, `GEMINI_API_KEY` | A provider registers when its key is present |
| `LOCAL_LLM_URL`, `LOCAL_LLM_API_KEY` | Registers a `local` OpenAI-compatible offline provider (takes precedence over `OLLAMA_BASE_URL`) |
| `OLLAMA_BASE_URL`, `OLLAMA_API_KEY` | Convenience alias registering `local` when `LOCAL_LLM_URL` is unset (appends `/v1` if missing) |
| `OPENROUTER_API_KEY`, `OPENROUTER_BASE_URL` | Registers `openrouter` using `https://openrouter.ai/api/v1` by default |
| `DECISION_BACKEND_URL`, `DECISION_BACKEND_NAME` | Optional HTTP JSON classifier backend for `decision.classify` and `POST /api/v1/decisions/classify` (default name: `http-classifier`) |
| `DECISION_BACKEND_ALLOWED_HOSTS`, `DECISION_BACKEND_CREDENTIAL_ID`, `DECISION_BACKEND_TIMEOUT_MS` | SSRF allowlist (defaults to endpoint host), optional vault bearer credential ID, and positive timeout in ms (default `10000`) |
| `DECISION_BACKEND_LOCAL_ONLY`, `DECISION_BACKEND_FALLBACK_LLM` | `true` enforces loopback/private classifier host; `true` allows fallback to an LLM target on timeout/5xx (never on privacy/SSRF errors) |
| `EMBEDDING_URL`, `EMBEDDING_API_KEY`, `EMBEDDING_MODEL`, `EMBEDDING_LOCAL_ONLY`, `EMBEDDING_TIMEOUT_MS` | OpenAI-compatible `/embeddings` provider for hybrid vector + BM25 RAG (timeout default `15000` ms; external calls redact secrets/PII) |
| `GOAL_PLANNER_MODEL`, `GOAL_PLANNER_PROVIDER` | Set the default model and optional provider filter for requested LLM goal planning. The workspace must have a matching enabled model connection. |
| `MAX_FILE_BYTES` | Per-file upload and artifact byte limit (default `8388608` / 8 MiB, valid range `1`–`67108864` / 64 MiB) |
| `MODEL_PRICING_JSON` | Model rates keyed by `provider/model`. Text and decision calls use `inputUsdPerMillion` and `outputUsdPerMillion`. Image generation uses `image.usdMicrosPerRequest` and `image.maxTokens`. Speech transcription/synthesis uses `audio.usdMicrosPerRequest` and `audio.maxTokens`. Caps require the corresponding prices or token estimates. |
| `ORCH_API_URL` | CLI trace/replay default is `http://127.0.0.1:8080/api/v1`. Override with `-api` |
| `VITE_API_URL`, `VITE_WS_URL` | Optional browser build-time endpoint overrides. Defaults use same-origin REST and WebSocket paths |
| `TEST_DB_URL` | Enables PostgreSQL integration tests against a disposable database with schema creation/drop rights |

Provider registration (`internal/config/providers.go`) · Server entry (`cmd/server/main.go`) · CLI commands (`cmd/orch/commands.go`) · Browser client (`ui/src/api/client.ts`) · WebSocket hook (`ui/src/hooks/useWebSocket.ts`)

For an image-only or audio-only model, set `MODEL_PRICING_JSON` to a mapping such as `{"openai/gpt-image-1":{"image":{"usdMicrosPerRequest":50000,"maxTokens":4096}}}` or `{"openai/whisper-1":{"audio":{"usdMicrosPerRequest":6000,"maxTokens":1024}}}`. Use values appropriate for the provider connection and the requests it allows. `usdMicrosPerRequest` is the workspace's estimate per request. `maxTokens` is the local reservation and settlement estimate when provider usage is unavailable. Provider-reported usage can exceed that estimate. A workspace without a spend cap can omit the request price. A workspace without a token cap can omit the token estimate. A price of zero declares a free operation. Text rates can be omitted for image-only or audio-only models.

Goal planning resolves a configured model through the requesting workspace’s model connections. If the chosen connection has a vault credential, scope it to agent ID `goal-planner`, the connection’s provider, and the `generate` action. A request can select its own model and provider via `plannerModel` and `plannerProvider`. Plan admission returns an error when the selected planner is unavailable.

For ElevenLabs text-to-speech, enroll a workspace model connection with `provider: "elevenlabs"`, `accountType: "api_key"`, `privacy: "standard"`, a required `credentialId` referencing a vault entry scoped to `(taskId, "elevenlabs", "generate")`, and explicitly configured `models` (for example `["eleven_multilingual_v2"]`). Configure `MODEL_PRICING_JSON` with an `audio` entry (for example `{"elevenlabs/eleven_multilingual_v2":{"audio":{"usdMicrosPerRequest":100,"maxTokens":30}}}`) when workspace spend or token caps are active. Custom endpoints must use HTTPS (or loopback HTTP for tests) without credentials, queries, or fragments. Entitlement verification checks configured models against `/v1/models` without widening the configured list.

PostgreSQL workspaces with pgvector use optional cosine HNSW indexes for 384, 768, 1024 and 1536 dimensions. Plain PostgreSQL, other dimensions and selective searches with too few indexed candidates use the existing Go ranking. Migration 000046 adds indexes to existing embedding arrays without rewriting them.
