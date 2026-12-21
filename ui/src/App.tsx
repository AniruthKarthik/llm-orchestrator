import { lazy, Suspense } from 'react';
import { BrowserRouter as Router, Routes, Route } from 'react-router-dom';
import { ThemeProvider } from '@/components/layout/ThemeProvider';
import { SessionGate } from '@/components/layout/SessionGate';
import { DashboardLayout } from '@/components/layout/DashboardLayout';
import { ErrorBoundary } from '@/components/ui/ErrorBoundary';
import { Toaster } from '@/components/ui/Toaster';

const DashboardPage = lazy(() => import('@/pages/DashboardPage'));
const WorkflowsPage = lazy(() => import('@/pages/WorkflowsPage'));
const WorkflowBuilderPage = lazy(() => import('@/pages/WorkflowBuilderPage'));
const TemplatesPage = lazy(() => import('@/pages/TemplatesPage'));
const PublishedAppPage = lazy(() => import('@/pages/PublishedAppPage'));
const ExecutionsPage = lazy(() => import('@/pages/ExecutionsPage'));
const ConfigPage = lazy(() => import('@/pages/ConfigPage'));
const ProvidersPage = lazy(() => import('@/pages/ProvidersPage'));
const AgentsPage = lazy(() => import('@/pages/AgentsPage'));
const ArtifactsPage = lazy(() => import('@/pages/ArtifactsPage'));
const QueuesPage = lazy(() => import('@/pages/QueuesPage'));

function App() {
  return (
    <ThemeProvider>
      <Router>
        <ErrorBoundary fallbackTitle="Application Error">
          <Routes>
            <Route
              path="/apps/:slug"
              element={
                <Suspense fallback={<p role="status" className="p-8 text-sm text-muted-foreground">Loading app…</p>}>
                  <PublishedAppPage />
                </Suspense>
              }
            />
            <Route
              path="/*"
              element={
                <SessionGate>
                  <DashboardLayout>
                    <ErrorBoundary fallbackTitle="Page Error">
                      <Suspense fallback={<p role="status" className="p-8 text-sm text-muted-foreground">Loading page…</p>}>
                        <Routes>
                          <Route path="/" element={<DashboardPage />} />
                          <Route path="/workflows" element={<WorkflowsPage />} />
                          <Route path="/workflows/new" element={<WorkflowBuilderPage />} />
                          <Route path="/workflows/:id" element={<WorkflowBuilderPage />} />
                          <Route path="/templates" element={<TemplatesPage />} />
                          <Route path="/executions" element={<ExecutionsPage />} />
                          <Route path="/queues" element={<QueuesPage />} />
                          <Route path="/agents" element={<AgentsPage />} />
                          <Route path="/providers" element={<ProvidersPage />} />
                          <Route path="/artifacts" element={<ArtifactsPage />} />
                          <Route path="/config" element={<ConfigPage />} />
                        </Routes>
                      </Suspense>
                    </ErrorBoundary>
                  </DashboardLayout>
                  <Toaster />
                </SessionGate>
              }
            />
          </Routes>
        </ErrorBoundary>
      </Router>
    </ThemeProvider>
  );
}

export default App;
