import { lazy, Suspense } from 'react';
import { createBrowserRouter, Outlet, RouterProvider } from 'react-router-dom';
import { ThemeProvider } from '@/components/layout/ThemeProvider';
import { SessionGate } from '@/components/layout/SessionGate';
import { DirtyGuardProvider } from '@/context/DirtyGuardContext';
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
const GoalsPage = lazy(() => import('@/pages/GoalsPage'));
const ArtifactsPage = lazy(() => import('@/pages/ArtifactsPage'));
const QueuesPage = lazy(() => import('@/pages/QueuesPage'));
const NotFoundPage = lazy(() => import('@/pages/NotFoundPage'));

function OperatorShell() {
  return (
    <SessionGate>
      <DirtyGuardProvider>
        <DashboardLayout>
          <ErrorBoundary fallbackTitle="Page Error">
            <Suspense fallback={<p role="status" className="p-8 text-sm text-muted-foreground">Loading page…</p>}>
              <Outlet />
            </Suspense>
          </ErrorBoundary>
        </DashboardLayout>
        <Toaster />
      </DirtyGuardProvider>
    </SessionGate>
  );
}

const router = createBrowserRouter([
  {
    path: '/apps/:slug',
    element: (
      <Suspense fallback={<p role="status" className="p-8 text-sm text-muted-foreground">Loading app…</p>}>
        <PublishedAppPage />
      </Suspense>
    ),
  },
  {
    element: <OperatorShell />,
    children: [
      { path: '/', element: <DashboardPage /> },
      { path: '/workflows', element: <WorkflowsPage /> },
      { path: '/workflows/new', element: <WorkflowBuilderPage /> },
      { path: '/workflows/:id', element: <WorkflowBuilderPage /> },
      { path: '/templates', element: <TemplatesPage /> },
      { path: '/executions', element: <ExecutionsPage /> },
      { path: '/queues', element: <QueuesPage /> },
      { path: '/agents', element: <AgentsPage /> },
      { path: '/goals', element: <GoalsPage /> },
      { path: '/providers', element: <ProvidersPage /> },
      { path: '/artifacts', element: <ArtifactsPage /> },
      { path: '/config', element: <ConfigPage /> },
      { path: '*', element: <NotFoundPage /> },
    ],
  },
]);

function App() {
  return (
    <ThemeProvider>
      <ErrorBoundary fallbackTitle="Application Error">
        <RouterProvider router={router} />
      </ErrorBoundary>
    </ThemeProvider>
  );
}

export default App;
