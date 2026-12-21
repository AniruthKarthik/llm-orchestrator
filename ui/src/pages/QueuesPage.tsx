import { usePagedResource } from '@/hooks/usePagedResource';
import { Pagination } from '@/components/Pagination';
import { useWsContext } from '@/context/WsContext';
import type { Task } from '@/types';
import { useEffect, useState } from 'react';
import { Search, ListTodo, Loader2, RefreshCw } from 'lucide-react';
import { useWorkflowStore } from '@/store/useWorkflowStore';
import { PageHeader, StatusBadge, ErrorAlert, EmptyState } from '@/components/ui/primitives';
import { cn } from '@/lib/utils';

export default function QueuesPage() {
  const [search, setSearch] = useState('');
  const queueTasks = usePagedResource<Task>('/queues', search, 5_000);
  const { refresh } = queueTasks;
  const { addListener, isConnected } = useWsContext();
  const statusCounts = useWorkflowStore((state) => state.metrics?.queueCounts);
  const metricsError = useWorkflowStore((state) => state.metricsError);

  useEffect(() => addListener((event) => {
    if (event.type.startsWith('TASK_') && event.type !== 'TASK_TOKEN_USAGE') refresh();
  }), [addListener, refresh]);
  useEffect(() => { if (isConnected) refresh(); }, [isConnected, refresh]);

  return (
    <div className="px-6 sm:px-8 py-7 max-w-[1440px] w-full mx-auto space-y-6 animate-rise">
      <PageHeader
        eyebrow="RUNTIME / SCHEDULER QUEUE"
        title="Queue Management"
        description="Live ledger of pending, running, and approval-gated tasks. Auto-refreshes every 5 seconds."
        actions={
          <button
            type="button"
            onClick={refresh}
            disabled={queueTasks.isLoading}
            className="inline-flex items-center gap-1.5 h-8 text-xs font-medium text-foreground border border-border-strong bg-card px-3 rounded-md hover:bg-secondary transition-all shadow-[var(--shadow-card)] disabled:opacity-50"
          >
            <RefreshCw size={13} className={cn(queueTasks.isLoading && 'animate-spin')} />
            Refresh
          </button>
        }
      />

      {queueTasks.error && <ErrorAlert message={queueTasks.error} onRetry={refresh} />}
      {metricsError && <ErrorAlert message={metricsError} />}

      <div className="editorial-card-static overflow-hidden grid grid-cols-1 md:grid-cols-3 divide-y md:divide-y-0 md:divide-x divide-border">
        {[
          { label: 'Pending', count: statusCounts?.PENDING ?? '—', tone: 'text-foreground', bar: 'bg-border-strong' },
          { label: 'Running', count: statusCounts?.RUNNING ?? '—', tone: 'text-info-text', bar: 'bg-info-text' },
          { label: 'Awaiting Approval', count: statusCounts?.WAITING_FOR_APPROVAL ?? '—', tone: 'text-warning-text', bar: 'bg-gold' },
        ].map((s) => (
          <div key={s.label} className="relative px-6 py-5">
            <span aria-hidden="true" className={cn('absolute top-0 inset-x-0 h-[2px]', s.bar)} />
            <div className="font-mono text-[10px] font-medium text-muted-foreground uppercase tracking-[0.12em]">{s.label}</div>
            <div className={cn('font-display text-[42px] font-medium tabular-nums mt-2 leading-none', s.tone)}>{s.count}</div>
          </div>
        ))}
      </div>

      <div className="editorial-card-static overflow-hidden">
        <div className="px-5 py-3 border-b border-border flex flex-wrap items-center justify-between gap-3 bg-secondary/55">
          <span className="inline-flex items-center gap-2 font-mono text-[10px] uppercase tracking-[0.12em] font-semibold text-foreground">
            <span className="w-1.5 h-1.5 rounded-full bg-primary" aria-hidden="true" />
            Global Task Queue
          </span>
          <div className="relative">
            <Search size={13} className="absolute left-2.5 top-2 text-muted-foreground" />
            <input
              className="h-7 w-56 bg-card border border-input rounded-md text-xs pl-8 pr-2.5 text-foreground placeholder:text-muted-foreground focus:outline-none focus:border-primary focus:ring-2 focus:ring-primary/20"
              placeholder="Search by ID, workflow, or name…"
              value={search}
              onChange={(e) => setSearch(e.target.value)}
            />
          </div>
        </div>
        <div className="overflow-x-auto">
          {queueTasks.isLoading && queueTasks.data.length === 0 ? (
            <div className="py-20 flex justify-center">
              <Loader2 size={20} className="animate-spin text-primary" />
            </div>
          ) : queueTasks.data.length === 0 ? (
            <EmptyState
              icon={<ListTodo size={20} />}
              title={search ? 'No tasks match your search' : 'The task queue is empty'}
              description={search ? 'Try clearing or adjusting your filter.' : 'Pending, running, and approval-gated tasks appear here.'}
            />
          ) : (
            <table className="w-full text-left border-collapse text-xs">
              <thead>
                <tr className="bg-secondary/35 border-b border-border font-mono text-[10px] text-muted-foreground font-semibold uppercase tracking-[0.1em]">
                  <th className="px-5 py-2.5">Task ID</th>
                  <th className="px-5 py-2.5">Name</th>
                  <th className="px-5 py-2.5">Workflow</th>
                  <th className="px-5 py-2.5">Status</th>
                  <th className="px-5 py-2.5">Created At</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-border font-medium">
                {queueTasks.data.map((task) => (
                  <tr key={JSON.stringify([task.workflowId, task.id])} className="hover:bg-secondary/45 transition-colors">
                    <td className="px-5 py-3 font-mono text-[11px] text-foreground">{task.id}</td>
                    <td className="px-5 py-3 text-foreground">{task.name || '—'}</td>
                    <td className="px-5 py-3 text-muted-foreground font-mono text-[11px]">{task.workflowId}</td>
                    <td className="px-5 py-3"><StatusBadge status={task.status} /></td>
                    <td className="px-5 py-3 font-mono text-[11px] text-muted-foreground tabular-nums">
                      {new Date(task.createdAt).toLocaleString()}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
        </div>
        <Pagination {...queueTasks} />
      </div>
    </div>
  );
}
