# LLM Orchestrator: UI

The Atelier Control Room frontend for LLM Orchestrator — a light-first, dark-second React/TypeScript web application for authoring, validating, governing, and monitoring multi-agent DAG workflows, reusable templates, and standalone published apps.

## Tech Stack

- **Framework:** React 19 + TypeScript (strict)
- **Build Tool:** Vite 8
- **Styling & Theme:** Tailwind CSS v4, Atelier design tokens (warm archival paper light / midnight slate dark), bundled offline `@fontsource/fraunces`, `@fontsource/ibm-plex-sans`, and `@fontsource/ibm-plex-mono`
- **Graph & Data Visualization:** `@xyflow/react` (strict directed DAG builder), `recharts`
- **Primitives & Icons:** `@radix-ui/react-dialog`, `lucide-react`, `date-fns`
- **State & Realtime:** Zustand (`useWorkflowStore`), shared `SessionContext`, `DirtyGuardContext`, and WebSocket (`/api/v1/ws`)

## Project Structure

- `src/api`: Axios client (`client.ts`) with CSRF header management and normalized server errors.
- `src/components/builder`: `TaskNode.tsx` and extracted `TaskInspector.tsx` (explicit named-agent precedence, typed `file.create` inputs, JSON input/options editors, keyboard/touch dependency checklist).
- `src/components/layout`: `SessionGate.tsx`, dual-tier `DashboardLayout.tsx`, `CommandPalette.tsx` (with debounced server-side workflow search), `HelpModal.tsx`, `ThemeProvider.tsx`.
- `src/components/ui`: Editorial primitives (`StatusBadge`, `PageHeader`, `ErrorAlert`, `EmptyState`), `ConfirmDialog`, `Skeleton`, `InMemoryBanner`, `Toaster`, `ErrorBoundary`.
- `src/context`: `SessionContext`, `DirtyGuardContext`, `ThemeContext`, `WsContext`.
- `src/lib`: Pure, unit-tested helpers (`workflowGraph.ts`, `executionEvents.ts`, `permissions.ts`, `downloadArtifact.ts`, `searchCatalog.ts`, `status.ts`).
- `src/pages`: Dashboard, Workflows, WorkflowBuilder, Templates & Published Apps, PublishedApp (standalone shell with zero operator chrome), Executions & ExecutionHistory, Queues, Agents, Goals, Providers, Artifacts, Config (Settings), NotFound.

## Development & Verification

```bash
cd ui
npm ci
npm run lint
npx tsc -b --noEmit
node --test tests/*.test.mjs
npm run build
```

### Browser Suites (requires Go + Playwright Chromium)

Each suite launches a disposable loopback `browser_smoke` server in memory mode with synthetic fixtures and no external credentials:

```bash
npm run test:browser          # Core workflow, approval, rejection, artifacts, files
npm run test:browser:u01      # Connector connect/revoke/refresh, agents, builder, triggers, RBAC
npm run test:browser:u03      # Pinned template app publish, standalone shell, download policy, revoke
node smoke/alignment-check.mjs # Alignment regressions (UI-01..UI-21, mobile layout, focus restore)
node smoke/providers.mjs       # Workspace model connection CRUD, local_only guard, verify, routing preview, RBAC
```

## Notes

- All API calls use relative `/api/v1` paths (proxied by Vite in dev, or nginx `orchestrator:8080` in the standalone container).
- Role-aware UI affordances mirror `internal/api/members.go`; backend RBAC remains the authority.
- Workflow status filtering and filtered `total` counts are server-backed via `GET /api/v1/workflows?after=&search=&status=&limit=`.
- When `API_KEY` authentication is active, the masthead exposes a server-backed **Sign out** control calling `DELETE /api/v1/session` (clearing the HttpOnly session cookie with CSRF protection).
- The Dashboard **Published Agents** KPI is backed by `metrics.catalogAgents` (published `agent_heads`, excluding draft and runtime/generated agents).
- `/providers` supports owner-gated CRUD and entitlement verification for Workspace Model Connections (`PUT/DELETE/POST verify /api/v1/models/connections/{id}`) plus a role-open Routing Policy Simulator (`POST /api/v1/models/route`).
- `/goals` lists and filters delegated goal runs (`GET /api/v1/goals`), lets operators/owners submit or cancel goals, and inspects validated plan steps, pending approvals, and handoff traces.
