# Dependencies

The tables list manifest declarations. The Go module requires Go 1.25.9. The Node 22 toolchain installs the frontend from its lockfile with `npm ci`. Full lockfile contents are outside this knowledge base.

## Go dependencies

| Module | Declared version/status | Use in repository |
|---|---|---|
| `github.com/golang-migrate/migrate/v4` | v4.19.1, direct | The store applies numbered up migrations through the file source and PostgreSQL driver. |
| `github.com/jackc/pgx/v5` | v5.9.2, direct | Connection pool, transactions, queries, error classification and readiness. |
| `github.com/gorilla/websocket` | v1.5.3, marked indirect though directly imported | The API upgrader and socket read/write lifecycle in `internal/api/websocket.go`. |
| `gopkg.in/yaml.v3` | v3.0.1, marked indirect | YAML workflow parser (`internal/dsl/dsl.go:8,48-53`). |
| `github.com/joho/godotenv` | v1.5.1, marked indirect | Load `.env` in Config.Load (`internal/config/config.go:7,28-32`). |
| `github.com/jackc/pgpassfile` | v1.0.0 indirect | Declared transitively with pgx; no direct import. |
| `github.com/jackc/pgservicefile` | commit-pinned version in go.mod indirect | pgx transitive service configuration support; no direct import. |
| `github.com/jackc/puddle/v2` | v2.2.2 indirect | pgxpool transitive dependency; no direct import. |
| `github.com/lib/pq` | v1.10.9 indirect | Transitive/migration driver dependency per manifest; no direct import in checked-in Go files. |
| `golang.org/x/sync` | v0.18.0 indirect | Transitive dependency; no direct import. |
| `golang.org/x/text` | v0.31.0 indirect | Transitive dependency; no direct import. |

`net/http`, `encoding/json`, `context`, slog, sync, etc. are standard library. There are no provider SDKs: adapters issue HTTP via internal `httpclient`.

## Frontend dependencies

Manifest: `ui/package.json:12-48`.

| Package | Declared range | Observed use |
|---|---:|---|
| React / React DOM | ^19.2.6 | Component tree, hooks, root rendering. |
| React Router DOM | ^7.15.1 | BrowserRouter/Routes/Route, Link/navigation/params. |
| `@xyflow/react` | ^12.10.2 | Workflow DAG canvas, nodes, edges, viewport. |
| Axios | ^1.16.1 | REST client/interceptor. |
| Zustand | ^5.0.13 | Workflow and toast global state. |
| `lucide-react` | ^1.16.0 | UI icons. |
| Tailwind CSS / `@tailwindcss/vite` | ^4.3.0 | utility classes and Vite integration. |
| `clsx` / `tailwind-merge` | ^2.1.1 / ^3.6.0 | `cn` conditional class assembly/deduplication. |
| Radix Dialog/Dropdown/Tabs | ranges in package.json | Declared UI primitives; direct source usage should be checked before attributing runtime behavior. |
| Recharts | ^3.8.1 | Declared chart library; checked-in page imports do not show use in current page inventory. |
| class-variance-authority, date-fns, tailwindcss-animate | ranges in package.json | Declared; no use found by source import inventory so far. |
| Vite / React plugin | ^8.0.12 / ^6.0.1 | Dev server and build; React transform. |
| TypeScript / typescript-eslint | ~6.0.2 / ^8.59.2 | Type checking and lint config. |
| ESLint, React Hooks, React Refresh, globals | ranges in package.json | UI lint configuration. |
| PostCSS / autoprefixer | ranges in package.json | CSS tooling declared. |
| Node/React type packages, `@eslint/js` | ranges in package.json | Type and lint support. |

`ui/package-lock.json` is excluded from content capture; exact resolved versions and integrity hashes are therefore not reproduced. The merged release ran reproducible npm installs and the UI build. Manifest declarations alone do not establish runtime use.

