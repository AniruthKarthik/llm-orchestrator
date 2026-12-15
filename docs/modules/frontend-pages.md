# Frontend pages

| Page | Data and behavior |
| --- | --- |
| Dashboard (`ui/src/pages/DashboardPage.tsx`) | Uses shared metrics and WebSocket context, plus workflow and agent summaries |
| Workflows (`ui/src/pages/WorkflowsPage.tsx`) | Searchable keyset pages, workflow actions, execution refreshes and expandable task results |
| Execution monitor (`ui/src/pages/ExecutionsPage.tsx`) | Live stream, cursor-based audit backfill, event filtering, and current approval decisions |
| Execution history (`ui/src/pages/ExecutionHistory.tsx`) | Run selection, detail, attempts, outputs, resume/cancel, and usage, cost and latency analytics |
| Queues (`ui/src/pages/QueuesPage.tsx`) | Searchable task projections, aggregate counts, five-second polling and task event refreshes |
| Agents (`ui/src/pages/AgentsPage.tsx`) | Saved agent records and registry agents |
| Providers (`ui/src/pages/ProvidersPage.tsx`) | Configured providers with model catalogs and per-provider discovery errors |
| Artifacts (`ui/src/pages/ArtifactsPage.tsx`) | Lists current artifact projections. Selected-run outputs are available in Execution History, and archived outputs are available through the REST API |
| Config (`ui/src/pages/ConfigPage.tsx`) | Compose feature access and error handling when editing is disabled |

The [workflow builder](workflow-builder.md) is documented separately. [Frontend foundation](frontend-foundation.md) describes the shared application state and client behavior.
