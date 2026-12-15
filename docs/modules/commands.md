# Executable entry points

## HTTP server

`cmd/server` loads dotenv, initializes memory or PostgreSQL, takes ownership of the configured schema and reconciles unfinished runs. It registers configured providers, builds the executor with panic recovery and output validation, starts the supervisor, wires buffered audit logging, and serves REST, WebSocket and the built SPA. Signals trigger admission stop, cancellation, graceful HTTP shutdown, component drain and store close. Server command (`cmd/server/main.go`)

## CLI

`orch workflow.yaml` loads and compiles a definition, registers configured providers, executes locally in memory and displays task results and recorded model usage. It prompts for approvals unless `-auto-approve` is set. Rejection or EOF records a rejected decision. Legacy explicit demo agent IDs are isolated in the CLI compatibility helper. CLI entry (`cmd/orch/main.go`) · Legacy agents (`cmd/orch/legacy_agents.go`)

`orch lint` and `orch scaffold` work offline. `orch trace` and `orch replay` read a server's trace API with optional API-key authorization. Replay reconstructs recorded results from a terminal run without calling providers. CLI subcommands (`cmd/orch/commands.go`) · Examples (`examples`)

## Groq diagnostic

`cmd/testgroq` is a separate diagnostic for local runs with a Groq credential. It is distinct from automated adapter tests, which use local fake HTTP servers. Groq command (`cmd/testgroq/main.go`)

## Inspect a run through the CLI

`orch trace [-api URL] [-json] RUN_ID` accepts active or terminal runs. Its default output is a text event timeline. `orch replay [-api URL] RUN_ID` requires a terminal run and defaults to JSON containing stored execution details, analytics and the reconstructed event timeline. The CLI resolves the endpoint from `-api`, then `ORCH_API_URL`, then the default loopback API. It reads `API_KEY` for the administrator header, validates the endpoint URL, and follows paged trace responses with one-minute overall and 15-second per-request limits. It refuses an HTTP redirect and reports a repeated page cursor as an error. Replay never starts new provider work.
