# Configuration reference

The server loads dotenv before configuring structured logging. Existing environment variables take precedence over values in `.env`. The example leaves database and provider credentials empty. Configuration loader (`internal/config/config.go`) · Environment template (`.env.example`)

| Name | Default and effect |
| --- | --- |
| `SERVER_HOST`, `SERVER_PORT` | `127.0.0.1` and `:8080` for a local binary. Container setup selects a listener suitable for the container network |
| `DATABASE_URL` | Empty selects memory storage |
| `ALLOW_MEMORY_FALLBACK` | Only `true` allows memory mode after a configured PostgreSQL initialization failure |
| `MIGRATIONS_PATH` | `migrations` |
| `LOG_LEVEL` | Info unless set to `debug` |
| `API_KEY` | Empty disables API authentication. When set, enables administrator header authentication and browser login |
| `ALLOWED_ORIGIN` | Defaults to `*` for REST CORS. WebSocket upgrades allow same-origin and one explicitly configured foreign origin |
| `ENABLE_COMPOSE_EDITING` | Only `true` with `API_KEY` registers the compose editing routes |
| `WORKFLOW_TRIGGER_KEYS_JSON` | Optional JSON object mapping allowed workflow IDs to unique scoped credentials. Requires `API_KEY` |
| `GROQ_API_KEY`, `OPENAI_API_KEY`, `ANTHROPIC_API_KEY`, `GEMINI_API_KEY` | A provider registers when its key is present |
| `MODEL_PRICING_JSON` | Model rates keyed by `provider/model`. Supply `inputUsdPerMillion` and `outputUsdPerMillion`. Generation reservations require a matching rate when the workspace sets a positive spend cap. Set both rates to zero for a free model. |
| `ORCH_API_URL` | CLI trace/replay default is `http://127.0.0.1:8080/api/v1`. Override with `-api` |
| `VITE_API_URL`, `VITE_WS_URL` | Optional browser build-time endpoint overrides. Defaults use same-origin REST and WebSocket paths |
| `TEST_DB_URL` | Enables PostgreSQL integration tests against a disposable database with schema creation/drop rights |

Provider registration (`internal/config/providers.go`) · Server entry (`cmd/server/main.go`) · CLI commands (`cmd/orch/commands.go`) · Browser client (`ui/src/api/client.ts`) · WebSocket hook (`ui/src/hooks/useWebSocket.ts`)
