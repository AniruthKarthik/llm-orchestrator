import { Fragment, useEffect, useState, useCallback } from 'react';
import { useNavigate, useSearchParams } from 'react-router-dom';
import { formatDistanceToNow } from 'date-fns';
import {
  Plus,
  Play,
  Trash2,
  Edit2,
  Search,
  GitBranch,
  Clock,
  Loader2,
  ChevronDown,
  ChevronRight,
  CheckCircle2,
  XCircle,
  AlertTriangle,
  Circle,
  RefreshCw,
  LayoutList,
  LayoutGrid,
} from 'lucide-react';
import { usePagedResource } from '@/hooks/usePagedResource';
import { Pagination } from '@/components/Pagination';
import { useWsContext } from '@/context/WsContext';
import { useSession } from '@/context/SessionContext';
import { getCapabilities } from '@/lib/permissions';
import { useWorkflowStore } from '@/store/useWorkflowStore';
import { PageHeader, StatusBadge, ErrorAlert, EmptyState } from '@/components/ui/primitives';
import { ConfirmDialog } from '@/components/ui/ConfirmDialog';
import { CardListSkeleton } from '@/components/ui/Skeleton';
import { cn } from '@/lib/utils';
import api from '@/api/client';
import type { Task, Workflow } from '@/types';

function TaskStatusIcon({ status }: { status: string }) {
  const s = (status || '').toUpperCase();
  if (s === 'COMPLETED') return <CheckCircle2 size={14} className="text-success-text shrink-0" />;
  if (s === 'FAILED') return <XCircle size={14} className="text-danger-text shrink-0" />;
  if (s === 'RUNNING') return <Loader2 size={14} className="animate-spin text-info-text shrink-0" />;
  if (s === 'WAITING_FOR_APPROVAL') return <AlertTriangle size={14} className="text-warning-text shrink-0" />;
  return <Circle size={14} className="text-muted-foreground shrink-0" />;
}

function WorkflowResultsRow({ workflowId }: { workflowId: string }) {
  const [tasks, setTasks] = useState<Task[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [expandedTask, setExpandedTask] = useState<string | null>(null);

  useEffect(() => {
    const controller = new AbortController();
    api.get(`/workflows/${workflowId}`, { signal: controller.signal })
      .then((res) => {
        if (controller.signal.aborted) return;
        const taskMap: Record<string, Task> = res.data?.tasks ?? {};
        setTasks(Object.values(taskMap));
        setError(null);
      })
      .catch((err) => {
        if (!controller.signal.aborted) {
          setError(err?.response?.data?.error ?? err.message ?? 'Failed to load tasks');
        }
      })
      .finally(() => {
        if (!controller.signal.aborted) setLoading(false);
      });
    return () => controller.abort();
  }, [workflowId]);

  if (loading) {
    return (
      <div className="px-6 py-4 bg-secondary/40 border-t border-border flex items-center gap-2 text-xs text-muted-foreground">
        <Loader2 size={13} className="animate-spin text-primary" /> Loading task results…
      </div>
    );
  }
  if (error) {
    return (
      <div className="px-6 py-3 bg-danger-bg border-t border-danger-border text-xs text-danger-text">
        {error}
      </div>
    );
  }
  if (tasks.length === 0) {
    return (
      <div className="px-6 py-3 bg-secondary/30 border-t border-border text-xs text-muted-foreground">
        No tasks found for this workflow.
      </div>
    );
  }

  return (
    <div className="border-t border-border bg-secondary/30 divide-y divide-border/70">
      {tasks.map((task) => {
        const isOpen = expandedTask === task.id;
        return (
          <Fragment key={task.id}>
            <button
              type="button"
              onClick={() => setExpandedTask(isOpen ? null : task.id)}
              className="w-full px-6 py-2.5 flex items-center gap-3 text-left hover:bg-secondary/70 transition-colors"
            >
              <TaskStatusIcon status={task.status} />
              <span className="text-xs font-medium text-foreground">{task.name || task.id}</span>
              <StatusBadge status={task.status} />
              {task.provider && (
                <span className="font-mono text-[11px] text-muted-foreground ml-auto">
                  {task.provider}{task.model ? ` / ${task.model}` : ''}
                </span>
              )}
              {(task.output || task.error) && (
                <span className={cn('text-muted-foreground', !task.provider && 'ml-auto')}>
                  {isOpen ? <ChevronDown size={13} /> : <ChevronRight size={13} />}
                </span>
              )}
            </button>
            {isOpen && (
              <div className="px-10 py-3.5 bg-background/60 border-t border-border/60 space-y-3 max-w-3xl">
                {task.error && (
                  <div className="bg-danger-bg border border-danger-border rounded-md p-3">
                    <p className="font-mono text-[10px] font-semibold text-danger-text mb-1 uppercase tracking-wider">Error</p>
                    <pre className="text-xs text-danger-text font-mono whitespace-pre-wrap break-all">{task.error}</pre>
                  </div>
                )}
                {task.output && Object.keys(task.output).length > 0 && (
                  <div className="bg-success-bg/70 border border-success-border rounded-md p-3">
                    <p className="font-mono text-[10px] font-semibold text-success-text mb-1.5 uppercase tracking-wider">Output</p>
                    {typeof task.output.response === 'string' ? (
                      <div className="text-xs leading-relaxed text-foreground whitespace-pre-wrap bg-card p-3 rounded-sm border border-border">
                        {task.output.response}
                      </div>
                    ) : typeof task.output.output === 'string' ? (
                      <div className="text-xs leading-relaxed text-foreground whitespace-pre-wrap bg-card p-3 rounded-sm border border-border">
                        {task.output.output}
                      </div>
                    ) : (
                      <pre className="text-xs text-console-fg bg-console-bg border border-console-border p-3 rounded-sm font-mono whitespace-pre-wrap break-all">
                        {JSON.stringify(task.output, null, 2)}
                      </pre>
                    )}
                  </div>
                )}
                {task.input && Object.keys(task.input).length > 0 && (
                  <div className="bg-card border border-border rounded-md p-3">
                    <p className="font-mono text-[10px] font-semibold text-muted-foreground mb-1 uppercase tracking-wider">Input</p>
                    <pre className="text-xs text-foreground font-mono whitespace-pre-wrap break-all">
                      {JSON.stringify(task.input, null, 2)}
                    </pre>
                  </div>
                )}
              </div>
            )}
          </Fragment>
        );
      })}
    </div>
  );
}

const STATUS_FILTERS = ['ALL', 'RUNNING', 'COMPLETED', 'FAILED', 'PENDING'] as const;

export default function WorkflowsPage() {
  const { deleteWorkflow, executeWorkflow } = useWorkflowStore();
  const { role } = useSession();
  const caps = getCapabilities(role);
  const canAuthor = !role || caps.canAuthor;
  const canOperate = !role || caps.canOperate;

  const navigate = useNavigate();
  const [searchParams, setSearchParams] = useSearchParams();
  const search = searchParams.get('q') ?? '';
  const rawStatus = (searchParams.get('status') ?? 'ALL').toUpperCase();
  const statusFilter: (typeof STATUS_FILTERS)[number] =
    (STATUS_FILTERS as readonly string[]).includes(rawStatus) ? (rawStatus as (typeof STATUS_FILTERS)[number]) : 'ALL';
  const viewMode: 'list' | 'grid' = searchParams.get('view') === 'grid' ? 'grid' : 'list';

  const setSearch = (val: string) => {
    setSearchParams((prev) => {
      const next = new URLSearchParams(prev);
      if (val) next.set('q', val);
      else next.delete('q');
      return next;
    }, { replace: true });
  };
  const setStatusFilter = (st: (typeof STATUS_FILTERS)[number]) => {
    setSearchParams((prev) => {
      const next = new URLSearchParams(prev);
      if (st === 'ALL') next.delete('status');
      else next.set('status', st);
      return next;
    }, { replace: true });
  };
  const setViewMode = (mode: 'list' | 'grid') => {
    setSearchParams((prev) => {
      const next = new URLSearchParams(prev);
      if (mode === 'list') next.delete('view');
      else next.set('view', mode);
      return next;
    }, { replace: true });
  };

  const [actionInProgress, setActionInProgress] = useState<string | null>(null);
  const [expandedResults, setExpandedResults] = useState<string | null>(null);
  const [pendingDelete, setPendingDelete] = useState<{ id: string; name: string } | null>(null);

  const workflows = usePagedResource<Workflow>('/workflows', search);
  const { refresh } = workflows;
  const { addListener, isConnected } = useWsContext();

  useEffect(() => addListener((event) => {
    if (event.type.startsWith('WORKFLOW_')) refresh();
  }), [addListener, refresh]);
  useEffect(() => { if (isConnected) refresh(); }, [isConnected, refresh]);

  const handleRun = useCallback(async (id: string, e: React.MouseEvent) => {
    e.stopPropagation();
    setActionInProgress(id + '-run');
    await executeWorkflow(id);
    refresh();
    setActionInProgress(null);
  }, [executeWorkflow, refresh]);

  const requestDelete = (id: string, name: string, e: React.MouseEvent) => {
    e.stopPropagation();
    setPendingDelete({ id, name });
  };

  const confirmDelete = useCallback(async () => {
    if (!pendingDelete) return;
    const { id } = pendingDelete;
    if (expandedResults === id) setExpandedResults(null);
    setActionInProgress(id + '-delete');
    if (await deleteWorkflow(id)) refresh();
    setActionInProgress(null);
  }, [deleteWorkflow, expandedResults, pendingDelete, refresh]);

  const toggleResults = useCallback((id: string, e: React.MouseEvent) => {
    e.stopPropagation();
    setExpandedResults((cur) => (cur === id ? null : id));
  }, []);

  const visibleWorkflows = statusFilter === 'ALL'
    ? workflows.data
    : workflows.data.filter((w) => (w.status || 'PENDING').toUpperCase() === statusFilter);
  const hasMorePages = workflows.hasNext;

  if (workflows.error) {
    return (
      <div className="px-4 sm:px-8 py-7 max-w-[1440px] w-full mx-auto">
        <ErrorAlert title="Failed to Load Workflows" message={workflows.error} onRetry={refresh} />
      </div>
    );
  }

  return (
    <div className="px-4 sm:px-8 py-7 max-w-[1440px] w-full mx-auto space-y-6 animate-rise min-w-0">
      <PageHeader
        eyebrow="LIBRARY / DAG DEFINITIONS"
        title="Workflows"
        description="Author, launch, and inspect structured multi-step workflows across your workspace."
        actions={
          canAuthor ? (
            <button
              type="button"
              onClick={() => navigate('/workflows/new')}
              className="btn-primary inline-flex items-center gap-1.5 h-8 px-3.5 rounded-md bg-primary text-primary-foreground text-xs font-medium hover:bg-primary-hover transition-all"
            >
              <Plus size={14} />
              New Workflow
            </button>
          ) : undefined
        }
      />

      {/* Elevated Filter & View Bar (responsive wrap, honest per-page counts — UI-07, UI-13, UI-15, UI-16) */}
      <div className="editorial-card-static px-3.5 py-2.5 flex flex-col lg:flex-row lg:items-center justify-between gap-3">
        <div className="flex flex-wrap items-center gap-1.5 min-w-0">
          <span className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground mr-1">
            On this page:
          </span>
          {STATUS_FILTERS.map((st) => {
            const count = st === 'ALL'
              ? workflows.data.length
              : workflows.data.filter((w) => (w.status || 'PENDING').toUpperCase() === st).length;
            const active = statusFilter === st;
            return (
              <button
                key={st}
                type="button"
                aria-pressed={active}
                onClick={() => setStatusFilter(st)}
                className={cn(
                  'inline-flex items-center gap-1.5 px-2.5 py-1 rounded-sm font-mono text-[10px] uppercase tracking-[0.08em] border transition-all',
                  active
                    ? 'bg-primary text-primary-foreground border-primary shadow-xs font-semibold'
                    : 'bg-background border-border text-foreground/80 hover:text-foreground hover:bg-secondary',
                )}
              >
                <span>{st}</span>
                <span className={cn('tabular-nums text-[10px]', active ? 'text-primary-foreground' : 'text-muted-foreground')}>
                  {count}
                </span>
              </button>
            );
          })}
        </div>

        <div className="flex flex-wrap items-center gap-2 min-w-0">
          <div className="relative flex-1 sm:flex-initial min-w-[160px]">
            <Search className="absolute left-2.5 top-2 text-muted-foreground" size={13} />
            <label htmlFor="workflow-search-input" className="sr-only">Search workflows</label>
            <input
              id="workflow-search-input"
              type="text"
              placeholder="Search workflows…"
              value={search}
              onChange={(e) => setSearch(e.target.value)}
              className="h-8 w-full sm:w-56 bg-background border border-input rounded-md pl-8 pr-3 text-xs text-foreground placeholder:text-muted-foreground focus:outline-none focus:bg-card focus:border-primary focus:ring-2 focus:ring-primary/20 transition-all"
            />
          </div>
          <div className="inline-flex rounded-md border border-border bg-background overflow-hidden shrink-0">
            <button
              type="button"
              aria-pressed={viewMode === 'list'}
              onClick={() => setViewMode('list')}
              aria-label="List view"
              className={cn('p-1.5 transition-colors', viewMode === 'list' ? 'bg-accent text-primary' : 'text-muted-foreground hover:text-foreground')}
            >
              <LayoutList size={14} />
            </button>
            <button
              type="button"
              aria-pressed={viewMode === 'grid'}
              onClick={() => setViewMode('grid')}
              aria-label="Grid view"
              className={cn('p-1.5 border-l border-border transition-colors', viewMode === 'grid' ? 'bg-accent text-primary' : 'text-muted-foreground hover:text-foreground')}
            >
              <LayoutGrid size={14} />
            </button>
          </div>
          <button
            type="button"
            onClick={refresh}
            disabled={workflows.isLoading}
            className="inline-flex items-center gap-1.5 h-8 text-xs font-medium text-muted-foreground hover:text-foreground border border-border bg-background px-2.5 rounded-md hover:bg-secondary transition-colors disabled:opacity-50 shrink-0"
          >
            <RefreshCw size={12} className={cn(workflows.isLoading && 'animate-spin')} />
            Refresh
          </button>
        </div>
      </div>

      {/* Catalog Body */}
      {workflows.isLoading && workflows.data.length === 0 ? (
        <CardListSkeleton rows={4} />
      ) : visibleWorkflows.length === 0 ? (
        <div className="border border-dashed border-border rounded-md bg-card/50">
          <EmptyState
            icon={<GitBranch size={20} />}
            title={
              statusFilter !== 'ALL' && hasMorePages
                ? `No ${statusFilter.toLowerCase()} workflows on this page`
                : search || statusFilter !== 'ALL'
                  ? 'No matching workflows'
                  : 'No workflows yet'
            }
            description={
              statusFilter !== 'ALL' && hasMorePages
                ? 'Status filtering applies to the currently loaded page only. Use Next below to check additional pages.'
                : search || statusFilter !== 'ALL'
                  ? 'Adjust your search or status filter.'
                  : 'Create your first workflow to orchestrate agents, tools, and approvals.'
            }
            action={
              statusFilter !== 'ALL' && hasMorePages ? (
                <button
                  type="button"
                  onClick={workflows.next}
                  className="inline-flex items-center gap-1.5 h-8 px-3.5 rounded-md border border-primary/40 bg-primary-soft text-primary text-xs font-medium hover:opacity-90"
                >
                  Check next page →
                </button>
              ) : !search && statusFilter === 'ALL' && canAuthor ? (
                <button
                  type="button"
                  onClick={() => navigate('/workflows/new')}
                  className="btn-primary inline-flex items-center gap-1.5 h-8 px-3 rounded-md bg-primary text-primary-foreground text-xs font-medium hover:bg-primary-hover transition-all"
                >
                  <Plus size={13} /> Create workflow
                </button>
              ) : undefined
            }
          />
        </div>
      ) : viewMode === 'grid' ? (
        <div className="grid grid-cols-1 md:grid-cols-2 lg:grid-cols-3 gap-5">
          {visibleWorkflows.map((workflow) => {
            const taskCount = workflow.taskCount ?? (workflow.tasks ? Object.keys(workflow.tasks).length : 0);
            const st = (workflow.status || '').toUpperCase();
            const topRule =
              st === 'COMPLETED' ? 'bg-success-text'
              : st === 'RUNNING' ? 'bg-info-text'
              : st === 'FAILED' ? 'bg-danger-text'
              : st === 'WAITING_FOR_APPROVAL' ? 'bg-warning-text'
              : 'bg-border-strong';
            return (
              <div
                key={workflow.id}
                className="editorial-card overflow-hidden flex flex-col justify-between"
              >
                <span aria-hidden="true" className={cn('h-[3px] w-full', topRule)} />
                <div className="p-5 flex-1 space-y-2.5">
                  <div className="flex items-start justify-between gap-2">
                    <button
                      type="button"
                      onClick={() => navigate(`/workflows/${workflow.id}`)}
                      className="font-display text-xl font-medium text-foreground text-left hover:text-primary transition-colors leading-snug"
                    >
                      {workflow.name}
                    </button>
                    <StatusBadge status={workflow.status} />
                  </div>
                  <p className="text-xs text-muted-foreground line-clamp-2 leading-relaxed">
                    {workflow.description || workflow.id}
                  </p>
                </div>
                <div className="px-5 py-3 border-t border-border bg-secondary/35 flex items-center justify-between gap-2 text-[11px] font-mono text-muted-foreground">
                  <span className="tabular-nums inline-flex items-center gap-1">
                    <GitBranch size={11} className="text-primary" />
                    {taskCount} {taskCount === 1 ? 'node' : 'nodes'}
                  </span>
                  <div className="flex items-center gap-1">
                    <button
                      type="button"
                      onClick={() => navigate(`/workflows/${workflow.id}`)}
                      className="px-2.5 py-1 rounded-sm border border-border bg-card hover:bg-secondary text-foreground font-sans text-[11px] font-medium transition-colors"
                    >
                      {canAuthor ? 'Open' : 'View'}
                    </button>
                    {canOperate && (
                      <button
                        type="button"
                        onClick={(e) => void handleRun(workflow.id, e)}
                        disabled={actionInProgress === workflow.id + '-run' || workflow.status === 'RUNNING'}
                        className="p-1.5 rounded-sm border border-border bg-card hover:bg-success-bg hover:text-success-text hover:border-success-border disabled:opacity-40 transition-colors"
                        aria-label={`Run ${workflow.name}`}
                      >
                        <Play size={12} />
                      </button>
                    )}
                    {canAuthor && (
                      <button
                        type="button"
                        onClick={(e) => requestDelete(workflow.id, workflow.name, e)}
                        disabled={actionInProgress === workflow.id + '-delete' || workflow.status === 'RUNNING'}
                        className="p-1.5 rounded-sm border border-border bg-card hover:bg-danger-bg hover:text-danger-text hover:border-danger-border disabled:opacity-40 transition-colors"
                        aria-label={`Delete ${workflow.name}`}
                      >
                        <Trash2 size={12} />
                      </button>
                    )}
                  </div>
                </div>
              </div>
            );
          })}
        </div>
      ) : (
        <div className="editorial-card-static overflow-hidden divide-y divide-border">
          {visibleWorkflows.map((workflow) => {
            const taskCount = workflow.taskCount ?? (workflow.tasks ? Object.keys(workflow.tasks).length : 0);
            const isExpanded = expandedResults === workflow.id;
            const hasResults = ['COMPLETED', 'FAILED', 'RUNNING'].includes((workflow.status || '').toUpperCase());
            const st = (workflow.status || '').toUpperCase();
            const spine =
              st === 'COMPLETED' ? 'border-l-success-text'
              : st === 'RUNNING' ? 'border-l-info-text'
              : st === 'FAILED' ? 'border-l-danger-text'
              : st === 'WAITING_FOR_APPROVAL' ? 'border-l-warning-text'
              : 'border-l-border-strong';
            return (
              <Fragment key={workflow.id}>
                <div className={cn('px-5 py-4 border-l-[3px] flex flex-wrap items-center justify-between gap-4 hover:bg-secondary/45 transition-colors', spine, isExpanded && 'bg-secondary/35')}>
                  <div className="min-w-0 flex-1 space-y-1.5">
                    <div className="flex flex-wrap items-center gap-2.5">
                      <button
                        type="button"
                        onClick={(e) => hasResults ? toggleResults(workflow.id, e) : navigate(`/workflows/${workflow.id}`)}
                        className="font-display text-[19px] font-medium text-foreground hover:text-primary transition-colors text-left flex items-center gap-1.5"
                      >
                        {hasResults && (
                          isExpanded
                            ? <ChevronDown size={15} className="text-primary shrink-0" />
                            : <ChevronRight size={15} className="text-muted-foreground shrink-0" />
                        )}
                        <span>{workflow.name}</span>
                      </button>
                      <StatusBadge status={workflow.status} />
                    </div>
                    <div className="flex flex-wrap items-center gap-x-4 gap-y-1 text-xs text-muted-foreground">
                      <span className="truncate max-w-md">{workflow.description || workflow.id}</span>
                      <span className="font-mono text-[10px] tabular-nums inline-flex items-center gap-1 px-1.5 py-0.5 rounded-sm bg-secondary/70 border border-border">
                        <GitBranch size={10} className="text-primary" /> {taskCount} {taskCount === 1 ? 'node' : 'nodes'}
                      </span>
                      <span
                        title={new Date(workflow.createdAt).toLocaleString()}
                        className="font-mono text-[10px] tabular-nums inline-flex items-center gap-1"
                      >
                        <Clock size={11} /> {formatDistanceToNow(new Date(workflow.createdAt), { addSuffix: true })}
                      </span>
                    </div>
                  </div>

                  <div className="flex items-center gap-1.5 shrink-0">
                    {hasResults && (
                      <button
                        type="button"
                        onClick={(e) => toggleResults(workflow.id, e)}
                        className={cn(
                          'px-2.5 py-1.5 rounded-md border font-mono text-[10px] uppercase tracking-wider font-medium transition-colors',
                          isExpanded
                            ? 'border-primary/40 bg-primary-soft text-primary'
                            : 'border-border-strong/70 bg-background text-muted-foreground hover:text-foreground hover:bg-secondary'
                        )}
                      >
                        {isExpanded ? 'Hide' : 'Results'}
                      </button>
                    )}
                    <button
                      type="button"
                      onClick={() => navigate(`/workflows/${workflow.id}`)}
                      className="p-2 text-muted-foreground hover:text-foreground hover:bg-secondary rounded-md border border-transparent hover:border-border transition-colors"
                      title={canAuthor ? 'Edit Workflow' : 'View Workflow'}
                      aria-label={`${canAuthor ? 'Edit' : 'View'} ${workflow.name}`}
                    >
                      <Edit2 size={14} />
                    </button>
                    {canOperate && (
                      <button
                        type="button"
                        onClick={(e) => void handleRun(workflow.id, e)}
                        disabled={actionInProgress === workflow.id + '-run' || workflow.status === 'RUNNING'}
                        className="p-2 text-muted-foreground hover:text-success-text hover:bg-success-bg rounded-md transition-colors disabled:opacity-40"
                        title="Run Workflow"
                        aria-label={`Run ${workflow.name}`}
                      >
                        {actionInProgress === workflow.id + '-run'
                          ? <Loader2 size={14} className="animate-spin" />
                          : <Play size={14} />}
                      </button>
                    )}
                    {canAuthor && (
                      <button
                        type="button"
                        onClick={(e) => requestDelete(workflow.id, workflow.name, e)}
                        disabled={actionInProgress === workflow.id + '-delete' || workflow.status === 'RUNNING'}
                        className="p-2 text-muted-foreground hover:text-danger-text hover:bg-danger-bg rounded-md transition-colors disabled:opacity-40"
                        title="Delete Workflow"
                        aria-label={`Delete ${workflow.name}`}
                      >
                        {actionInProgress === workflow.id + '-delete'
                          ? <Loader2 size={14} className="animate-spin" />
                          : <Trash2 size={14} />}
                      </button>
                    )}
                  </div>
                </div>
                {isExpanded && <WorkflowResultsRow workflowId={workflow.id} />}
              </Fragment>
            );
          })}
        </div>
      )}

      <div className="editorial-card-static overflow-hidden">
        <Pagination {...workflows} />
      </div>

      <ConfirmDialog
        open={pendingDelete !== null}
        onOpenChange={(open) => { if (!open) setPendingDelete(null); }}
        title="Delete workflow?"
        description={pendingDelete ? `This will permanently delete "${pendingDelete.name}" and cannot be undone.` : ''}
        confirmLabel="Delete workflow"
        tone="danger"
        onConfirm={() => void confirmDelete()}
      />
    </div>
  );
}
