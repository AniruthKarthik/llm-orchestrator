# Repository configuration and build files

| File | Current role |
| --- | --- |
| `.env.example` | Local loopback server with empty database and provider keys, optional API key, trigger credentials, pricing and compose editing |
| `Makefile` | Builds server and CLI, installs/builds UI, runs race tests and startup smoke checks, and supplies development and deployment commands |
| Root Dockerfile (`Dockerfile`) | Builds UI with Node 22 and backend binaries with Go, then packages the app and migrations |
| Compose example (`docker-compose.yaml.example`) | PostgreSQL and orchestrator services with optional provider, auth and scoped trigger configuration |
| `go.mod` | Go 1.25.9 language version and pinned module requirements |
| CI workflow (`.github/workflows/ci.yml`) | PostgreSQL 16-backed Go and startup checks with a separate Node 22 UI and Chromium smoke job |
| Build ignores (`.dockerignore`) and UI build ignores (`ui/.dockerignore`) | Exclude generated and local inputs from image build contexts |

See [configuration](../configuration.md), [deployment](../build-and-deploy.md), and [frontend tooling](frontend-config.md) for consumer-specific details.
