# Agent Infrastructure Extensions

This document summarizes the agent-infrastructure extensions added through migration `000046` (originally landed on `feat/providers-connection-editor`, indexed and extended on `feat/audit-bugs-and-infra-gaps`).

## New Environment Variables

| Variable | Default | Purpose |
|---|---|---|
| `DECISION_BACKEND_URL` | *(empty)* | Optional external/local HTTP JSON classifier endpoint behind `decision.classify` and `POST /api/v1/decisions/classify`. |
| `DECISION_BACKEND_NAME` | `http-classifier` | Logical name for the configured decision backend. |
| `DECISION_BACKEND_ALLOWED_HOSTS` | endpoint host | Comma-separated SSRF allowlist for classifier requests and redirects. |
| `DECISION_BACKEND_CREDENTIAL_ID` | *(empty)* | Vault credential ID sent as `Authorization: Bearer <secret>`. |
| `DECISION_BACKEND_TIMEOUT_MS` | `10000` | Positive HTTP timeout in milliseconds. |
| `DECISION_BACKEND_LOCAL_ONLY` | `false` | Require loopback/private classifier host (enforces `local_only` ceiling). |
| `DECISION_BACKEND_FALLBACK_LLM` | `false` | Fall back to configured LLM target on classifier timeout/5xx (never on privacy/SSRF errors). |
| `EMBEDDING_URL` | *(empty)* | OpenAI-compatible `/embeddings` endpoint for hybrid vector + BM25 RAG. |
| `EMBEDDING_API_KEY` | *(empty)* | Optional bearer key for external embedding providers. |
| `EMBEDDING_MODEL` | *(empty)* | Embedding model identifier. |
| `EMBEDDING_LOCAL_ONLY` | `false` | Require loopback/private embedding host. |
| `EMBEDDING_TIMEOUT_MS` | `15000` | Positive embedding request timeout in milliseconds. |
| `MAX_FILE_BYTES` | `8388608` | Per-file upload/artifact limit (1 to `67108864` / 64 MiB). |
| `OLLAMA_BASE_URL` | *(empty)* | Convenience alias registering `local` when `LOCAL_LLM_URL` is unset (appends `/v1`). |
| `OPENROUTER_API_KEY` / `OPENROUTER_BASE_URL` | *(empty)* / `https://openrouter.ai/api/v1` | Convenience registration for OpenRouter (`openrouter` provider). |

## New API Endpoints & UI Routes

- **Decisions:** `POST /api/v1/decisions/classify` (operator/owner RBAC, maps `local_only` violation → `403`, budget exhaustion → `429`).
- **MCP Servers:** `GET/PUT/DELETE /api/v1/mcp/servers/{id}`, `GET /api/v1/mcp/servers`, `POST /api/v1/mcp/servers/{id}/tools` (see [docs/mcp-servers.md](mcp-servers.md)).
- **Goals:** `GET /api/v1/goals` (cursor `before`, `limit`, `status` filter), enriched `GET /api/v1/goals/{runID}` (`goal`, `plan`), and `/goals` UI page.
- **Providers UI:** Editable Workspace Model Connections CRUD/Verify + Routing Policy Preview on `/providers`.

## Migrations

- `000043_mcp_servers`: persistent MCP server registry table.
- `000044_pgvector_knowledge`: best-effort `CREATE EXTENSION IF NOT EXISTS vector` + `knowledge_chunks.embedding real[]` (safe on both `pgvector/pgvector:pg17` and plain `postgres:17-alpine`).
- `000045_files_max_bytes`: drops hardcoded 8 MiB `CHECK` constraint on `file_versions.data` so `MAX_FILE_BYTES` applies consistently across memory and PostgreSQL stores.


- `000046_knowledge_vector_index` adds optional cosine HNSW indexes for common embedding dimensions. The index build takes a write lock on `knowledge_chunks` in each workspace. Existing embedding arrays remain usable without pgvector.
