# External MCP Servers (5-Minute Setup)

`llm-orchestrator` supports registering external Model Context Protocol (MCP) servers once in the workspace registry so workflows and agents can discover (`tools/list`) and invoke (`tools/call`) remote or local tools without repeating inline endpoints.

## Supported Transports

- **`http`**: Stateless HTTP JSON-RPC 2.0 POST endpoint.
- **`streamable_http`**: Streamable HTTP (`Accept: application/json, text/event-stream`), propagating `Mcp-Session-Id` headers and supporting SSE response frames.
- **`sse`**: Classic SSE transport (`GET` event stream emitting an `endpoint` event + `POST` message calls).
- **`stdio`**: Local subprocess communicating over newline-delimited JSON-RPC on stdin/stdout.

## 1. Register an HTTP / Streamable HTTP Server (Owner only)

```bash
curl -X PUT http://127.0.0.1:8080/api/v1/mcp/servers/crm \
  -H "Authorization: Bearer $API_KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "transport": "streamable_http",
    "endpoint": "https://mcp.crm.example.com/rpc",
    "allowedHosts": ["mcp.crm.example.com"],
    "credentialId": "crm-mcp-token",
    "protocolVersion": "2025-03-26",
    "timeoutMs": 15000,
    "defaultSideEffect": true,
    "readOnlyTools": ["contacts.search", "deals.get"],
    "enabled": true
  }'
```

## 2. Register a Local `stdio` Server (Owner only)

```bash
curl -X PUT http://127.0.0.1:8080/api/v1/mcp/servers/fs-local \
  -H "Authorization: Bearer $API_KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "transport": "stdio",
    "command": "/usr/local/bin/my-mcp-server",
    "args": ["--root", "/srv/data"],
    "allowedCommands": ["/usr/local/bin/my-mcp-server"],
    "envAllowlist": ["MCP_LOG_LEVEL"],
    "defaultSideEffect": true,
    "readOnlyTools": ["read_file"],
    "enabled": true
  }'
```

## 3. Discover Sanitized Tools (`tools/list`)

Operators and owners can trigger live tool discovery and inspect sanitized schemas, side-effect flags, and `actionRevision` hashes:

```bash
curl -X POST http://127.0.0.1:8080/api/v1/mcp/servers/crm/tools \
  -H "Authorization: Bearer $API_KEY"
```

## 4. Call a Registered Tool in a Workflow

Reference `serverId` instead of repeating `endpoint`:

```json
{
  "name": "mcp.call",
  "input": {
    "serverId": "crm",
    "tool": "contacts.search",
    "arguments": { "query": "acme" }
  }
}
```

Use `mcp.list_tools` with `{"serverId": "crm"}` inside a workflow when dynamic discovery is needed at runtime.

## Security Constraints

- **Remote HTTP / SSE / Streamable HTTP**
  - HTTPS is required for all non-loopback endpoints (`http://` is permitted only for `127.0.0.1`, `localhost`, and `::1`).
  - Embedded URL credentials (`user:pass@host`) and fragments are rejected.
  - All hosts — including SSE `endpoint` events and redirects — are checked against `allowedHosts`. Credentialed requests reject all redirects.
  - `credentialId` must reference a vault entry ID (raw `sk-...` tokens or whitespace are rejected).
  - Responses are capped at 1 MiB and checked to ensure the bound credential is never echoed back.
- **`stdio` Subprocesses**
  - Commands are executed directly without a shell and **must** match an explicit entry in `allowedCommands`.
  - Environment variables are sanitized: only `PATH`, `HOME`, `TMPDIR`, `LANG`, and safe keys in `envAllowlist` are passed (keys like `LD_*`, `DYLD_*`, `NODE_OPTIONS`, `PYTHONPATH`, etc. are rejected).
  - Child processes are killed and reaped on context cancellation, timeout, or client close.
- **Tool Schema & Side-Effect Safety**
  - Discovered schemas are depth-limited (8), property-limited (64), stripped of `__proto__`/`constructor`/`prototype` and non-schema keys, and redacted for secrets/control characters.
  - Tools default to `sideEffect: true` unless listed in `readOnlyTools` or annotated `readOnlyHint: true` (and `destructiveHint: true` always marks a tool side-effecting). Write tools require explicit approval before dispatch.

