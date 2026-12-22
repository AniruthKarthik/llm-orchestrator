import { lazy, Suspense, useEffect } from 'react';
import { useWorkflowStore } from '@/store/useWorkflowStore';
import { useWsContext } from '@/context/WsContext';
import { useSession } from '@/context/SessionContext';
import { getCapabilities } from '@/lib/permissions';
import {
  Activity,
  Loader2,
  AlertTriangle,
  Download,
  ArrowUpRight,
  Plus,
  GitBranch,
  Package,
  Clock,
} from 'lucide-react';
import { Link } from 'react-router-dom';
import { formatDistanceToNow } from 'date-fns';
import { cn } from '@/lib/utils';
import { PageHeader, StatusBadge, EmptyState, ErrorAlert } from '@/components/ui/primitives';
import { Skeleton } from '@/components/ui/Skeleton';

const TokenUsageChart = lazy(() => import('@/components/dashboard/TokenUsageChart'));

function UtilizationBar({ used, limit }: { used: number; limit: number }) {
  if (!limit || limit <= 0) {
    return <div className="mt-2 font-mono text-[10px] uppercase tracking-wider text-muted-foreground">Unlimited</div>;
  }
  const pct = Math.min(100, Math.round((used / limit) * 100));
  const barColor =
    pct >= 90 ? 'bg-danger-text' : pct >= 70 ? 'bg-warning-text' : 'bg-primary';
  return (
    <div className="mt-2.5 space-y-1">
      <div className="h-1.5 w-full bg-secondary overflow-hidden rounded-sm">
        <div className={cn('h-full transition-all', barColor)} style={{ width: `${pct}%` }} />
      </div>
      <div className="font-mono text-[10px] text-muted-foreground tabular-nums">{pct}% of daily limit</div>
    </div>
  );
}

export default function DashboardPage() {
  const {
    workflows,
    agents,
    metrics,
    metricsLoading,
    metricsError,
    metricsLastUpdated,
    fetchWorkflows,
    fetchAgents,
    fetchMetrics,
  } = useWorkflowStore();
  const { events } = useWsContext();
  const { role } = useSession();
  const canAuthor = !role || getCapabilities(role).canAuthor;

  useEffect(() => {
    void fetchWorkflows();
    void fetchAgents();
    void fetchMetrics();
  }, [fetchWorkflows, fetchAgents, fetchMetrics]);

  const metricsUnavailable = !metrics && Boolean(metricsError);
  const activeWf = metrics?.activeWorkflows ?? workflows.data.filter((w) => w.status === 'RUNNING').length;
  const totalWf = metrics?.totalWorkflows ?? 0;
  const completedWf = metrics?.completedWorkflows ?? 0;
  const failedWf = metrics?.failedWorkflows ?? 0;

  const ledgerStats = [
    { to: '/executions', label: 'Active Workflows', value: metricsUnavailable ? '—' : activeWf, note: metricsUnavailable ? 'unavailable' : 'executing now', icon: <Activity size={13} />, accent: 'text-info-text bg-info-bg border-info-border', topBar: 'bg-info-text' },
    { to: '/queues', label: 'Tasks in Queue', value: metricsUnavailable || !metrics ? '—' : metrics.tasksInQueue, note: metricsUnavailable ? 'unavailable' : 'pending & running', icon: <Clock size={13} />, accent: 'text-warning-text bg-warning-bg border-warning-border', topBar: 'bg-gold' },
    { to: '/agents', label: 'Registered Agents', value: agents.error ? '—' : agents.data.length, note: agents.error ? 'unavailable' : 'catalog & runtime', icon: <Package size={13} />, accent: 'text-primary bg-accent border-primary/25', topBar: 'bg-primary' },
    { to: '/providers', label: 'Providers Online', value: metricsUnavailable || !metrics ? '—' : metrics.providersOnline, note: metricsUnavailable ? 'unavailable' : 'configured adapters', icon: <GitBranch size={13} />, accent: 'text-success-text bg-success-bg border-success-border', topBar: 'bg-success-text' },
    { to: '/executions', label: 'Session Events', value: events.length, note: 'streamed live', icon: <AlertTriangle size={13} />, accent: 'text-foreground bg-secondary border-border-strong/60', topBar: 'bg-border-strong' },
  ];

  const modelChartData = (metrics?.tokenUsage?.byModel ?? []).slice(0, 6).map((m) => ({
    name: m.model.length > 18 ? `${m.model.slice(0, 17)}…` : m.model,
    tokens: m.totalTokens,
  }));

  const completionRatio = totalWf > 0 ? Math.round((completedWf / totalWf) * 100) : 0;
  const activeRatio = totalWf > 0 ? Math.round((activeWf / totalWf) * 100) : 0;
  const failedRatio = totalWf > 0 ? Math.round((failedWf / totalWf) * 100) : 0;
  const circumference = 2 * Math.PI * 30;
  const compDash = (completionRatio / 100) * circumference;
  const activeDash = (activeRatio / 100) * circumference;
  const failDash = (failedRatio / 100) * circumference;

  return (
    <div className="px-4 sm:px-8 py-6 sm:py-7 max-w-[1440px] w-full mx-auto space-y-6 sm:space-y-8 animate-rise">
      <PageHeader
        eyebrow="WORKSPACE / COMMAND CENTER"
        title="Overview"
        description={`A calm operational ledger of active pipelines, daily budgets, and live workspace activity.${metricsLastUpdated ? ` Last updated ${metricsLastUpdated}.` : ''}`}
        actions={
          <>
            {metricsLoading && <Loader2 size={14} className="animate-spin text-muted-foreground mr-1" />}
            <Link
              to="/executions"
              className="inline-flex items-center gap-1.5 h-8 px-3 rounded-md border border-border-strong bg-card text-xs font-medium text-foreground hover:bg-secondary transition-all shadow-[var(--shadow-card)]"
            >
              Inspect executions
            </Link>
            {canAuthor && (
              <Link
                to="/workflows/new"
                className="btn-primary inline-flex items-center gap-1.5 h-8 px-3.5 rounded-md bg-primary text-primary-foreground text-xs font-medium hover:bg-primary-hover transition-all"
              >
                <Plus size={13} /> New workflow
              </Link>
            )}
          </>
        }
      />

      {metricsError && (
        <ErrorAlert
          title={metrics ? 'Metrics refresh failed — showing last known values' : 'Metrics unavailable'}
          message={metricsError}
          onRetry={() => void fetchMetrics()}
        />
      )}

      {/* Elevated Clickable Typographic Folio Ledger (compact on phones — UI-18) */}
      <section aria-label="Key metrics" className="editorial-card-static overflow-hidden">
        <div className="grid grid-cols-2 sm:grid-cols-3 lg:grid-cols-5 divide-y sm:divide-y-0 sm:divide-x divide-border">
          {ledgerStats.map((stat) => (
            <Link
              key={stat.label}
              to={stat.to}
              className="group relative px-4 py-3.5 sm:px-5 sm:py-5 flex flex-col justify-between gap-2 sm:gap-3 hover:bg-secondary/40 transition-colors"
            >
              <span aria-hidden="true" className={cn('absolute top-0 inset-x-0 h-[2px] opacity-0 group-hover:opacity-100 transition-opacity', stat.topBar)} />
              <div className="flex items-center justify-between gap-2">
                <span className="font-mono text-[10px] uppercase tracking-[0.12em] text-muted-foreground group-hover:text-foreground transition-colors">
                  {stat.label}
                </span>
                <span className={cn('w-6 h-6 rounded-sm border flex items-center justify-center shrink-0', stat.accent)}>
                  {stat.icon}
                </span>
              </div>
              {metricsLoading && !metrics ? (
                <Skeleton className="h-8 sm:h-10 w-16" />
              ) : (
                <span className="font-display text-[30px] sm:text-[42px] font-medium text-foreground tabular-nums leading-none tracking-[-0.03em]">
                  {stat.value}
                </span>
              )}
              <span className="text-[11px] text-muted-foreground inline-flex items-center justify-between gap-1">
                <span>{stat.note}</span>
                <ArrowUpRight size={11} className="opacity-0 group-hover:opacity-100 text-primary transition-opacity" />
              </span>
            </Link>
          ))}
        </div>
      </section>

      {/* Asymmetric 2:1 Editorial Workspace */}
      <div className="grid grid-cols-1 lg:grid-cols-12 gap-8 items-start">
        {/* Left Main Column */}
        <div className="lg:col-span-8 space-y-7">
          {/* Workflow Distribution Composition */}
          <section className="space-y-4">
            <div className="flex items-end justify-between border-b border-border pb-2.5">
              <div>
                <div className="inline-flex items-center gap-1.5 font-mono text-[10px] uppercase tracking-[0.12em] text-muted-foreground">
                  <span className="w-2 h-px bg-gold inline-block" aria-hidden="true" /> Distribution
                </div>
                <h2 className="font-display text-[22px] font-medium text-foreground mt-0.5">
                  Workflow Summary
                </h2>
              </div>
              <Link to="/workflows" className="inline-flex items-center gap-1 font-mono text-[10.5px] uppercase tracking-wider text-primary hover:underline">
                All workflows <ArrowUpRight size={12} />
              </Link>
            </div>

            {metrics ? (
              <div className="editorial-card-static p-5 space-y-5">
                <div className="flex flex-col sm:flex-row sm:items-center gap-5">
                  {/* Inline SVG completion ring */}
                  <div className="relative w-[78px] h-[78px] shrink-0">
                    <svg viewBox="0 0 76 76" className="w-full h-full -rotate-90" aria-hidden="true">
                      <circle cx="38" cy="38" r="30" fill="none" stroke="var(--secondary)" strokeWidth="7" />
                      {compDash > 0 && (
                        <circle
                          cx="38"
                          cy="38"
                          r="30"
                          fill="none"
                          stroke="var(--success-text)"
                          strokeWidth="7"
                          strokeDasharray={`${compDash} ${circumference}`}
                          strokeDashoffset={0}
                        />
                      )}
                      {activeDash > 0 && (
                        <circle
                          cx="38"
                          cy="38"
                          r="30"
                          fill="none"
                          stroke="var(--info-text)"
                          strokeWidth="7"
                          strokeDasharray={`${activeDash} ${circumference}`}
                          strokeDashoffset={-compDash}
                        />
                      )}
                      {failDash > 0 && (
                        <circle
                          cx="38"
                          cy="38"
                          r="30"
                          fill="none"
                          stroke="var(--danger-text)"
                          strokeWidth="7"
                          strokeDasharray={`${failDash} ${circumference}`}
                          strokeDashoffset={-(compDash + activeDash)}
                        />
                      )}
                    </svg>
                    <div className="absolute inset-0 flex flex-col items-center justify-center">
                      <span className="font-display text-lg font-semibold leading-none text-foreground tabular-nums">
                        {totalWf}
                      </span>
                      <span className="font-mono text-[8px] uppercase tracking-widest text-muted-foreground mt-0.5">
                        Total
                      </span>
                    </div>
                  </div>

                  <div className="flex-1 min-w-0 space-y-3">
                    {totalWf > 0 ? (
                      <div className="h-3 w-full bg-secondary flex gap-[2px] overflow-hidden rounded-sm p-[1px]">
                        {completedWf > 0 && (
                          <div className="h-full bg-success-text rounded-[1px]" style={{ width: `${(completedWf / totalWf) * 100}%` }} title={`Completed: ${completedWf}`} />
                        )}
                        {activeWf > 0 && (
                          <div className="h-full bg-info-text rounded-[1px]" style={{ width: `${(activeWf / totalWf) * 100}%` }} title={`Active: ${activeWf}`} />
                        )}
                        {failedWf > 0 && (
                          <div className="h-full bg-danger-text rounded-[1px]" style={{ width: `${(failedWf / totalWf) * 100}%` }} title={`Failed: ${failedWf}`} />
                        )}
                      </div>
                    ) : (
                      <div className="h-3 w-full bg-secondary rounded-sm" />
                    )}

                    <div className="grid grid-cols-2 sm:grid-cols-4 gap-3">
                      {[
                        { label: 'Total', value: totalWf, dot: 'bg-border-strong', spine: 'border-l-border-strong' },
                        { label: 'Active', value: activeWf, dot: 'bg-info-text', spine: 'border-l-info-text' },
                        { label: 'Completed', value: completedWf, dot: 'bg-success-text', spine: 'border-l-success-text' },
                        { label: 'Failed', value: failedWf, dot: 'bg-danger-text', spine: 'border-l-danger-text' },
                      ].map((item) => (
                        <div key={item.label} className={cn('bg-background/70 border border-border border-l-[3px] rounded-sm px-3.5 py-2.5', item.spine)}>
                          <div className="flex items-center gap-1.5 font-mono text-[9.5px] uppercase tracking-wider text-muted-foreground">
                            <span className={cn('w-1.5 h-1.5 rounded-full', item.dot)} />
                            {item.label}
                          </div>
                          <div className="font-display text-2xl font-medium text-foreground tabular-nums mt-1 leading-none">
                            {item.value}
                          </div>
                        </div>
                      ))}
                    </div>
                  </div>
                </div>
              </div>
            ) : (
              <div className="border border-dashed border-border rounded-md bg-card/50">
                <EmptyState
                  icon={metricsLoading ? <Loader2 size={18} className="animate-spin" /> : <Activity size={18} />}
                  title={metricsLoading ? 'Loading metrics…' : 'No metrics available'}
                  description={metricsLoading ? undefined : 'Could not reach the backend metrics endpoint.'}
                />
              </div>
            )}
          </section>

          {/* Budget & Usage Ledger */}
          {metrics?.budget && (
            <section className="space-y-4">
              <div className="flex flex-wrap items-end justify-between gap-2 border-b border-border pb-2.5">
                <div>
                  <div className="inline-flex items-center gap-1.5 font-mono text-[10px] uppercase tracking-[0.12em] text-muted-foreground">
                    <span className="w-2 h-px bg-gold inline-block" aria-hidden="true" /> UTC Day {metrics.budget.day}
                  </div>
                  <h2 className="font-display text-[22px] font-medium text-foreground mt-0.5">
                    Budget &amp; consumption
                  </h2>
                </div>
                <div className="flex items-center gap-2">
                  <a
                    href="/api/v1/metrics/export"
                    target="_blank"
                    rel="noreferrer"
                    className="inline-flex items-center gap-1.5 h-7 px-2.5 rounded-md border border-border-strong/70 bg-card text-[11px] font-mono text-foreground hover:bg-secondary transition-colors shadow-2xs"
                  >
                    <Download size={11} className="text-primary" /> JSON
                  </a>
                  <a
                    href="/api/v1/metrics/export?format=prometheus"
                    target="_blank"
                    rel="noreferrer"
                    className="inline-flex items-center gap-1.5 h-7 px-2.5 rounded-md border border-border-strong/70 bg-card text-[11px] font-mono text-foreground hover:bg-secondary transition-colors shadow-2xs"
                  >
                    <Download size={11} className="text-gold" /> PROM
                  </a>
                </div>
              </div>

              <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
                <div className="editorial-card p-5">
                  <div className="flex items-center justify-between">
                    <div className="font-mono text-[10px] uppercase tracking-[0.1em] text-muted-foreground">
                      Concurrent Runs
                    </div>
                    <span className="font-mono text-[9.5px] uppercase tracking-wider px-1.5 py-0.5 rounded-sm bg-accent text-accent-foreground border border-primary/20">
                      Slots
                    </span>
                  </div>
                  <div className="font-display text-3xl font-medium text-foreground tabular-nums mt-2 leading-none">
                    {metrics.budget.activeRuns}
                    {metrics.budget.policy.maxConcurrentRuns > 0 && (
                      <span className="font-mono text-xs text-muted-foreground font-normal">
                        {' '}/ {metrics.budget.policy.maxConcurrentRuns}
                      </span>
                    )}
                  </div>
                  <UtilizationBar used={metrics.budget.activeRuns} limit={metrics.budget.policy.maxConcurrentRuns} />
                </div>

                <div className="editorial-card p-5">
                  <div className="flex items-center justify-between">
                    <div className="font-mono text-[10px] uppercase tracking-[0.1em] text-muted-foreground">
                      Tokens (used + reserved)
                    </div>
                    <span className="font-mono text-[9.5px] uppercase tracking-wider px-1.5 py-0.5 rounded-sm bg-gold-soft text-warning-text border border-gold-border">
                      Quota
                    </span>
                  </div>
                  <div className="font-display text-3xl font-medium text-foreground tabular-nums mt-2 leading-none">
                    {(metrics.budget.usedTokens + metrics.budget.reservedTokens).toLocaleString()}
                    {metrics.budget.policy.maxTokensPerDay > 0 && (
                      <span className="font-mono text-xs text-muted-foreground font-normal">
                        {' '}/ {metrics.budget.policy.maxTokensPerDay.toLocaleString()}
                      </span>
                    )}
                  </div>
                  <UtilizationBar
                    used={metrics.budget.usedTokens + metrics.budget.reservedTokens}
                    limit={metrics.budget.policy.maxTokensPerDay}
                  />
                </div>

                <div className="editorial-card p-5">
                  <div className="flex items-center justify-between">
                    <div className="font-mono text-[10px] uppercase tracking-[0.1em] text-muted-foreground">
                      Spend USD (used + reserved)
                    </div>
                    <span className="font-mono text-[9.5px] uppercase tracking-wider px-1.5 py-0.5 rounded-sm bg-success-bg text-success-text border border-success-border">
                      Ledger
                    </span>
                  </div>
                  <div className="font-display text-3xl font-medium text-foreground tabular-nums mt-2 leading-none">
                    ${((metrics.budget.usedUsdMicros + metrics.budget.reservedUsdMicros) / 1_000_000).toFixed(4)}
                    {metrics.budget.policy.maxSpendUsdMicros > 0 && (
                      <span className="font-mono text-xs text-muted-foreground font-normal">
                        {' '}/ ${(metrics.budget.policy.maxSpendUsdMicros / 1_000_000).toFixed(2)}
                      </span>
                    )}
                  </div>
                  <UtilizationBar
                    used={metrics.budget.usedUsdMicros + metrics.budget.reservedUsdMicros}
                    limit={metrics.budget.policy.maxSpendUsdMicros}
                  />
                </div>

                <div className="editorial-card p-5">
                  <div className="flex items-center justify-between">
                    <div className="font-mono text-[10px] uppercase tracking-[0.1em] text-muted-foreground">
                      Unpriced Calls
                    </div>
                    <span className="font-mono text-[9.5px] uppercase tracking-wider px-1.5 py-0.5 rounded-sm bg-secondary text-muted-foreground border border-border">
                      Audit
                    </span>
                  </div>
                  <div className="font-display text-3xl font-medium text-foreground tabular-nums mt-2 leading-none">
                    {metrics.unpricedCalls ?? 0}
                  </div>
                  {metrics.unpricedModels && metrics.unpricedModels.length > 0 ? (
                    <div className="mt-2.5 font-mono text-[11px] text-warning-text truncate" title={metrics.unpricedModels.join(', ')}>
                      {metrics.unpricedModels.join(', ')}
                    </div>
                  ) : (
                    <div className="mt-2.5 text-[11px] text-muted-foreground">All calls priced</div>
                  )}
                </div>
              </div>

              {modelChartData.length > 0 && (
                <div className="editorial-card-static p-5 space-y-3">
                  <div className="flex items-center justify-between">
                    <span className="font-mono text-[10px] uppercase tracking-[0.12em] text-muted-foreground font-semibold">
                      Token usage by model
                    </span>
                    <span className="font-mono text-[10px] text-muted-foreground tabular-nums">
                      {(metrics.tokenUsage?.totalTokens ?? 0).toLocaleString()} total tokens
                    </span>
                  </div>
                  <Suspense fallback={<Skeleton className="h-44 w-full" />}>
                    <TokenUsageChart data={modelChartData} />
                  </Suspense>
                </div>
              )}
            </section>
          )}

          {/* Quick-Launch Editorial Trio */}
          <section className="grid grid-cols-1 sm:grid-cols-3 gap-4 pt-1">
            {[
              { to: '/workflows/new', icon: <GitBranch size={15} />, title: 'Draft a DAG', sub: 'Open the full-bleed builder canvas' },
              { to: '/templates', icon: <Package size={15} />, title: 'Templates & Apps', sub: 'Reuse blueprints or publish apps' },
              { to: '/executions', icon: <Activity size={15} />, title: 'Monitor & Review', sub: 'Approve actions and inspect traces' },
            ].map((card) => (
              <Link
                key={card.to}
                to={card.to}
                className="group editorial-card p-4 flex flex-col gap-2.5 hover:border-primary/60"
              >
                <div className="flex items-center justify-between">
                  <span className="w-8 h-8 rounded-sm bg-accent border border-primary/20 text-primary flex items-center justify-center group-hover:bg-primary group-hover:text-primary-foreground transition-colors">
                    {card.icon}
                  </span>
                  <ArrowUpRight size={14} className="text-muted-foreground group-hover:text-primary group-hover:translate-x-0.5 group-hover:-translate-y-0.5 transition-all" />
                </div>
                <div className="font-display text-base font-medium text-foreground">{card.title}</div>
                <div className="text-xs text-muted-foreground leading-snug">{card.sub}</div>
              </Link>
            ))}
          </section>
        </div>

        {/* Right Editorial Rail: Alerts + Recent Activity Timeline */}
        <aside className="lg:col-span-4 space-y-6">
          {metrics?.alerts && metrics.alerts.length > 0 && (
            <section className="rounded-md border border-warning-border border-l-4 border-l-gold bg-warning-bg/85 p-4 space-y-3 shadow-[var(--shadow-card)]">
              <h2 className="flex items-center gap-2 font-mono text-[10.5px] uppercase tracking-[0.12em] font-semibold text-warning-text">
                <AlertTriangle size={14} /> Operational Alerts ({metrics.alerts.length})
              </h2>
              <ul className="divide-y divide-warning-border/60 text-xs">
                {metrics.alerts.map((alert) => (
                  <li key={alert.code} className="py-2.5 first:pt-0 last:pb-0 space-y-1">
                    <div className="flex items-center gap-2">
                      <StatusBadge status={alert.severity}>{alert.severity}</StatusBadge>
                      <span className="font-mono font-semibold text-foreground">{alert.code}</span>
                    </div>
                    <p className="text-muted-foreground leading-snug">
                      {alert.message} <span className="font-mono tabular-nums">({alert.count})</span>
                    </p>
                  </li>
                ))}
              </ul>
            </section>
          )}

          <section className="editorial-card-static overflow-hidden">
            <div className="px-4 py-3 border-b border-border bg-secondary/55 flex items-center justify-between">
              <h3 className="inline-flex items-center gap-2 font-mono text-[10px] uppercase tracking-[0.12em] font-semibold text-foreground">
                <span className="w-1.5 h-1.5 rounded-full bg-primary" aria-hidden="true" />
                Recent Workflows
              </h3>
              <Link to="/executions" className="font-mono text-[10px] uppercase tracking-wider text-primary hover:underline">
                View all
              </Link>
            </div>

            {workflows.isLoading ? (
              <div className="p-4 space-y-3" role="status" aria-label="Loading recent workflows">
                {Array.from({ length: 4 }).map((_, i) => (
                  <div key={i} className="flex items-center justify-between gap-3">
                    <div className="space-y-1.5 flex-1">
                      <Skeleton className="h-4 w-3/4" />
                      <Skeleton className="h-3 w-1/2" />
                    </div>
                    <Skeleton className="h-5 w-16" />
                  </div>
                ))}
              </div>
            ) : workflows.data.length === 0 ? (
              <EmptyState
                icon={<Activity size={17} />}
                title="No workflows yet"
                description="Draft a workflow to see live activity here."
              />
            ) : (
              <ol className="divide-y divide-border">
                {workflows.data.slice(0, 8).map((wf) => (
                  <li key={wf.id}>
                    <Link
                      to={`/workflows/${wf.id}`}
                      className="px-4 py-3.5 hover:bg-secondary/55 transition-colors flex items-start justify-between gap-3 group"
                    >
                      <div className="min-w-0 space-y-1">
                        <div className="font-medium text-sm text-foreground truncate group-hover:text-primary transition-colors">{wf.name}</div>
                        <div
                          title={new Date(wf.createdAt).toLocaleString()}
                          className="font-mono text-[10px] text-muted-foreground tabular-nums inline-flex items-center gap-1"
                        >
                          <Clock size={10} />
                          {formatDistanceToNow(new Date(wf.createdAt), { addSuffix: true })}
                        </div>
                      </div>
                      <StatusBadge status={wf.status} />
                    </Link>
                  </li>
                ))}
              </ol>
            )}
          </section>
        </aside>
      </div>
    </div>
  );
}
