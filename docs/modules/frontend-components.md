# Frontend components and layout

- **DashboardLayout** owns navigation, theme, the shared WebSocket, storage banner and metrics polling. The token panel reads stored totals and can expand per-model usage. The current UI copy still labels the totals as session-only. In PostgreSQL mode the values persist across restarts.
- **SessionGate** checks the authentication status and displays a runtime API-key login before loading protected pages.
- **TaskNode** draws React Flow handles and status, provider and model labels and exposes child/delete actions to the builder.
- **Pagination** renders Previous and Next controls from page cursor availability and disables them during loading.
- **ErrorBoundary** contains React render failures and offers reload. Fetch errors are handled by the relevant page or resource.
- **InMemoryBanner** uses the reported storage mode and can be dismissed for the component's lifetime.
- **Toaster** renders notifications from the shared toast store. The layout emits notifications for run transitions, failures and approval waits.

[Frontend state and communication](frontend-foundation.md) · [Pages](frontend-pages.md)
