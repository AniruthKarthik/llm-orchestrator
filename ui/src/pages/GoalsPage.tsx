import { useCallback, useEffect, useState, type FormEvent } from 'react';
import { GitFork, Loader2, Play, Square, RefreshCw, AlertTriangle } from 'lucide-react';
import api from '@/api/client';
import { useSession } from '@/context/SessionContext';
import { toast } from '@/store/useToastStore';
import { PageHeader, StatusBadge, ErrorAlert, EmptyState } from '@/components/ui/primitives';
import { cn } from '@/lib/utils';

interface GoalSummary {
  runId: string;
  workflowId: string;
  status: string;
  error?: string;
  createdAt: string;
  startedAt?: string;
  finishedAt?: string;
}

interface GoalPlanSelection {
  stepId?: string;
  dependsOn?: string[];
  capability: string;
  agentId: string;
  version: number;
  requiresApproval?: boolean;
  reason: string;
}

interface GoalHandoff {
  id: string;
  childRunId: string;
  depth: number;
  capability: string;
  selectedAgentId: string;
  selectedAgentVersion: number;
  status: string;
  error?: string;
  output?: Record<string, unknown>;
}

interface GoalDetail {
  runId: string;
  workflowId: string;
  status: string;
  goal?: string;
  error?: string;
  plan?: {
    planner?: string;
    selections?: GoalPlanSelection[];
    planSteps?: GoalPlanSelection[];
    missingCapabilities?: string[];
  };
  handoffs: GoalHandoff[];
  result?: {
    merged?: Record<string, unknown>;
    partialFailure?: boolean;
    pendingApprovals?: string[];
  };
}

const fieldClass =
  'h-9 w-full rounded-md border border-input bg-background px-3 text-xs text-foreground placeholder:text-muted-foreground focus:outline-none focus:border-primary focus:ring-2 focus:ring-primary/20 transition-colors';
const labelClass = 'block font-mono text-[10px] font-medium uppercase tracking-[0.12em] text-muted-foreground mb-1';
const statusFilters = ['', 'RUNNING', 'COMPLETED', 'FAILED', 'CANCELED'];
const plannerLabels: Record<string, string> = { llm: 'LLM planner', capability: 'Capability matcher' };

export default function GoalsPage() {
  const session = useSession();
  const canOperate = session.role === 'owner' || session.role === 'operator';

  const [goals, setGoals] = useState<GoalSummary[]>([]);
  const [statusFilter, setStatusFilter] = useState('');
  const [loading, setLoading] = useState(true);
  const [listError, setListError] = useState('');
  const [nextCursor, setNextCursor] = useState('');
  const [hasMore, setHasMore] = useState(false);

  const [selectedId, setSelectedId] = useState<string | null>(null);
  const [detail, setDetail] = useState<GoalDetail | null>(null);
  const [detailError, setDetailError] = useState('');

  const [goalText, setGoalText] = useState('');
  const [maxTasks, setMaxTasks] = useState('16');
  const [maxDepth, setMaxDepth] = useState('2');
  const [maxTokens, setMaxTokens] = useState('');
  const [failurePolicy, setFailurePolicy] = useState('continue_on_failure');
  const [usePlanner, setUsePlanner] = useState(true);
  const [submitting, setSubmitting] = useState(false);
  const [submitError, setSubmitError] = useState('');

  const fetchGoals = useCallback(async (status: string, before = '', append = false) => {
    setLoading(true);
    setListError('');
    try {
      const params = new URLSearchParams({ limit: '25' });
      if (status) params.set('status', status);
      if (before) params.set('before', before);
      const { data } = await api.get<{ goals: GoalSummary[]; nextCursor?: string; hasMore?: boolean }>(
        `/goals?${params.toString()}`
      );
      const items = Array.isArray(data.goals) ? data.goals : [];
      setGoals((prev) => (append ? [...prev, ...items] : items));
      setNextCursor(data.nextCursor ?? '');
      setHasMore(Boolean(data.hasMore));
    } catch (err) {
      setListError(err instanceof Error ? err.message : 'Failed to load goals.');
    } finally {
      setLoading(false);
    }
  }, []);

  const fetchDetail = useCallback(async (runId: string) => {
    setDetailError('');
    try {
      const { data } = await api.get<GoalDetail>(`/goals/${encodeURIComponent(runId)}`);
      setDetail(data);
    } catch (err) {
      setDetailError(err instanceof Error ? err.message : 'Failed to load goal detail.');
    }
  }, []);

  useEffect(() => {
    const controller = new AbortController();
    const params = new URLSearchParams({ limit: '25' });
    if (statusFilter) params.set('status', statusFilter);
    api
      .get<{ goals: GoalSummary[]; nextCursor?: string; hasMore?: boolean }>(`/goals?${params.toString()}`, {
        signal: controller.signal,
      })
      .then(({ data }) => {
        setGoals(Array.isArray(data.goals) ? data.goals : []);
        setNextCursor(data.nextCursor ?? '');
        setHasMore(Boolean(data.hasMore));
        setListError('');
      })
      .catch((err) => {
        if (!controller.signal.aborted) {
          setListError(err instanceof Error ? err.message : 'Failed to load goals.');
        }
      })
      .finally(() => {
        if (!controller.signal.aborted) setLoading(false);
      });
    return () => controller.abort();
  }, [statusFilter]);

  useEffect(() => {
    if (!selectedId) return;
    const controller = new AbortController();
    api
      .get<GoalDetail>(`/goals/${encodeURIComponent(selectedId)}`, { signal: controller.signal })
      .then(({ data }) => {
        setDetail(data);
        setDetailError('');
      })
      .catch((err) => {
        if (!controller.signal.aborted) {
          setDetailError(err instanceof Error ? err.message : 'Failed to load goal detail.');
        }
      });
    return () => controller.abort();
  }, [selectedId]);

  async function handleSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    setSubmitError('');
    if (!goalText.trim()) {
      setSubmitError('Enter a goal to delegate.');
      return;
    }
    const payload: Record<string, unknown> = {
      goal: goalText.trim(),
      failurePolicy,
      usePlanner,
    };
    const parsedTasks = Number(maxTasks);
    if (Number.isInteger(parsedTasks) && parsedTasks > 0) payload.maxTasks = parsedTasks;
    const parsedDepth = Number(maxDepth);
    if (Number.isInteger(parsedDepth) && parsedDepth > 0) payload.maxDepth = parsedDepth;
    if (maxTokens.trim()) {
      const parsedTokens = Number(maxTokens);
      if (!Number.isInteger(parsedTokens) || parsedTokens < 0) {
        setSubmitError('Max tokens must be a non-negative whole number.');
        return;
      }
      payload.maxTokens = parsedTokens;
    }
    setSubmitting(true);
    try {
      const { data } = await api.post<{ runId: string; planner: string }>('/goals', payload);
      const planner = plannerLabels[data.planner] ?? data.planner;
      toast.success(`Goal submitted using ${planner} (${data.runId}).`);
      setGoalText('');
      setSelectedId(data.runId);
      await fetchGoals(statusFilter);
      await fetchDetail(data.runId);
    } catch (err) {
      setSubmitError(err instanceof Error ? err.message : 'Failed to start goal.');
    } finally {
      setSubmitting(false);
    }
  }

  async function handleCancel(runId: string) {
    try {
      await api.post(`/goals/${encodeURIComponent(runId)}/cancel`);
      toast.info(`Cancel requested for ${runId}.`);
      await fetchGoals(statusFilter);
      await fetchDetail(runId);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : 'Failed to cancel goal.');
    }
  }

  const planSteps = detail?.plan?.planSteps ?? detail?.plan?.selections ?? [];

  return (
    <div className="px-6 sm:px-8 py-7 max-w-[1440px] w-full mx-auto space-y-8 animate-rise">
      <PageHeader
        eyebrow="COORDINATION / DELEGATION"
        title="Goals & Hierarchical Planner"
        description="Submit multi-step goals, inspect validated delegation plans, approvals, and specialist handoff traces."
        actions={
          <button
            type="button"
            onClick={() => {
              void fetchGoals(statusFilter);
              if (selectedId) void fetchDetail(selectedId);
            }}
            className="h-8 px-3 rounded-md border border-border-strong bg-card text-xs font-medium text-foreground hover:bg-secondary inline-flex items-center gap-1.5"
          >
            <RefreshCw size={13} /> Refresh
          </button>
        }
      />

      {canOperate ? (
        <form onSubmit={handleSubmit} className="editorial-card-static p-5 space-y-4">
          <div className="font-mono text-[10px] uppercase tracking-[0.12em] text-muted-foreground">
            New Delegated Goal
          </div>
          {submitError && <ErrorAlert message={submitError} />}
          <div>
            <label htmlFor="goal-text" className={labelClass}>Goal</label>
            <textarea
              id="goal-text"
              rows={2}
              value={goalText}
              onChange={(e) => setGoalText(e.target.value)}
              placeholder="e.g. Audit Q4 invoices, flag discrepancies, and prepare an escalation summary"
              className="w-full rounded-md border border-input bg-background px-3 py-2 text-xs text-foreground placeholder:text-muted-foreground focus:outline-none focus:border-primary focus:ring-2 focus:ring-primary/20"
            />
          </div>
          <div className="grid grid-cols-2 sm:grid-cols-4 gap-3">
            <div>
              <label htmlFor="goal-tasks" className={labelClass}>Max Tasks (≤64)</label>
              <input id="goal-tasks" type="number" min={1} max={64} className={fieldClass} value={maxTasks} onChange={(e) => setMaxTasks(e.target.value)} />
            </div>
            <div>
              <label htmlFor="goal-depth" className={labelClass}>Max Depth (≤5)</label>
              <input id="goal-depth" type="number" min={1} max={5} className={fieldClass} value={maxDepth} onChange={(e) => setMaxDepth(e.target.value)} />
            </div>
            <div>
              <label htmlFor="goal-tokens" className={labelClass}>Token Budget</label>
              <input id="goal-tokens" type="number" min={0} className={fieldClass} value={maxTokens} onChange={(e) => setMaxTokens(e.target.value)} placeholder="Optional" />
            </div>
            <div>
              <label htmlFor="goal-policy" className={labelClass}>Failure Policy</label>
              <select id="goal-policy" className={fieldClass} value={failurePolicy} onChange={(e) => setFailurePolicy(e.target.value)}>
                <option value="continue_on_failure">continue_on_failure</option>
                <option value="fail_fast">fail_fast</option>
              </select>
            </div>
          </div>
          <div className="flex flex-wrap items-center justify-between gap-3">
            <label className="inline-flex items-center gap-2 text-xs text-foreground cursor-pointer">
              <input type="checkbox" className="accent-primary" checked={usePlanner} onChange={(e) => setUsePlanner(e.target.checked)} />
              <span>Require LLM planner</span>
            </label>
            <button
              type="submit"
              disabled={submitting}
              className="h-8 px-4 rounded-md bg-primary text-primary-foreground text-xs font-medium hover:bg-primary-hover disabled:opacity-50 inline-flex items-center gap-1.5"
            >
              {submitting ? <Loader2 size={13} className="animate-spin" /> : <Play size={13} />}
              Submit goal
            </button>
          </div>
        </form>
      ) : (
        <p className="text-xs text-muted-foreground bg-secondary/50 border border-border rounded-md px-3.5 py-2">
          Read-only view: submitting or canceling goals requires the operator or owner role.
        </p>
      )}

      <div className="grid grid-cols-1 lg:grid-cols-12 gap-6">
        <div className="lg:col-span-5 space-y-3">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <h2 className="font-display text-lg font-medium text-foreground flex items-center gap-2">
              <GitFork size={15} className="text-primary" /> Recent Goals
            </h2>
            <select
              aria-label="Filter goals by status"
              value={statusFilter}
              onChange={(e) => setStatusFilter(e.target.value)}
              className="h-8 rounded-md border border-input bg-background px-2.5 text-xs text-foreground"
            >
              {statusFilters.map((s) => (
                <option key={s || 'ALL'} value={s}>{s || 'All statuses'}</option>
              ))}
            </select>
          </div>

          {listError && <ErrorAlert message={listError} onRetry={() => void fetchGoals(statusFilter)} />}

          {loading && goals.length === 0 ? (
            <div className="p-8 flex justify-center bg-card border border-border rounded-md">
              <Loader2 className="animate-spin h-5 w-5 text-primary" />
            </div>
          ) : goals.length === 0 ? (
            <div className="bg-card border border-dashed border-border rounded-md">
              <EmptyState icon={<GitFork size={18} />} title="No goals recorded" description="Submit a goal above to coordinate specialists." />
            </div>
          ) : (
            <div className="space-y-2">
              {goals.map((g) => (
                <button
                  key={g.runId}
                  type="button"
                  onClick={() => setSelectedId(g.runId)}
                  className={cn(
                    'w-full text-left rounded-md border p-3.5 transition-colors space-y-1.5',
                    selectedId === g.runId
                      ? 'border-primary bg-accent/40'
                      : 'border-border bg-card hover:bg-secondary/50'
                  )}
                >
                  <div className="flex items-center justify-between gap-2">
                    <span className="font-mono text-xs text-foreground truncate">{g.runId}</span>
                    <StatusBadge status={g.status} />
                  </div>
                  <div className="text-[11px] font-mono text-muted-foreground">
                    {new Date(g.createdAt).toLocaleString()}
                  </div>
                  {g.error && <div className="text-[11px] text-danger-text truncate">{g.error}</div>}
                </button>
              ))}
              {hasMore && (
                <button
                  type="button"
                  disabled={loading}
                  onClick={() => void fetchGoals(statusFilter, nextCursor, true)}
                  className="w-full h-8 rounded-md border border-border-strong bg-card text-xs font-medium text-foreground hover:bg-secondary"
                >
                  Load more
                </button>
              )}
            </div>
          )}
        </div>

        <div className="lg:col-span-7 space-y-4">
          {detailError && <ErrorAlert message={detailError} />}
          {!detail ? (
            <div className="p-10 text-center bg-card border border-dashed border-border rounded-md text-xs text-muted-foreground">
              Select a goal run to inspect its delegation plan, handoffs, approvals, and merged output.
            </div>
          ) : (
            <div className="editorial-card-static p-5 space-y-5">
              <div className="flex flex-wrap items-start justify-between gap-3">
                <div className="space-y-1 min-w-0">
                  <div className="font-mono text-[10px] uppercase tracking-[0.12em] text-muted-foreground">
                    {detail.plan?.planner ? plannerLabels[detail.plan.planner] ?? detail.plan.planner : 'Goal Trace'}
                  </div>
                  <h3 className="font-display text-xl font-medium text-foreground break-words">
                    {detail.goal || detail.runId}
                  </h3>
                  <div className="font-mono text-[11px] text-muted-foreground">{detail.runId}</div>
                </div>
                <div className="flex items-center gap-2">
                  <StatusBadge status={detail.status} />
                  {canOperate && detail.status === 'RUNNING' && (
                    <button
                      type="button"
                      onClick={() => void handleCancel(detail.runId)}
                      className="h-7 px-2.5 rounded-sm border border-danger-border bg-danger-bg text-[11px] font-medium text-danger-text inline-flex items-center gap-1"
                    >
                      <Square size={11} /> Cancel
                    </button>
                  )}
                </div>
              </div>

              {detail.result?.pendingApprovals && detail.result.pendingApprovals.length > 0 && (
                <div className="flex items-center gap-2 rounded-md border border-warning-border bg-warning-bg px-3 py-2 text-xs text-warning-text">
                  <AlertTriangle size={14} className="shrink-0" />
                  <span>Pending approvals: {detail.result.pendingApprovals.join(', ')}</span>
                </div>
              )}

              {planSteps.length > 0 && (
                <div className="space-y-2">
                  <div className="font-mono text-[10px] uppercase tracking-[0.12em] text-muted-foreground">
                    Validated Plan ({planSteps.length} steps)
                  </div>
                  <div className="space-y-1.5">
                    {planSteps.map((s, idx) => (
                      <div key={s.stepId || `${s.agentId}-${idx}`} className="rounded-sm border border-border bg-secondary/40 px-3 py-2 text-xs space-y-1">
                        <div className="flex flex-wrap items-center justify-between gap-2">
                          <span className="font-mono font-medium text-foreground">
                            {s.stepId || s.capability} → {s.agentId}@v{s.version}
                          </span>
                          {s.requiresApproval && <StatusBadge status="WAITING_FOR_APPROVAL" />}
                        </div>
                        {s.dependsOn && s.dependsOn.length > 0 && (
                          <div className="font-mono text-[10px] text-muted-foreground">
                            dependsOn: {s.dependsOn.join(', ')}
                          </div>
                        )}
                      </div>
                    ))}
                  </div>
                </div>
              )}

              <div className="space-y-2">
                <div className="font-mono text-[10px] uppercase tracking-[0.12em] text-muted-foreground">
                  Handoff Trace ({detail.handoffs?.length ?? 0})
                </div>
                {(!detail.handoffs || detail.handoffs.length === 0) ? (
                  <p className="text-xs text-muted-foreground">No handoffs recorded yet.</p>
                ) : (
                  <div className="space-y-2">
                    {detail.handoffs.map((h) => (
                      <div key={h.id} className="rounded-sm border border-border bg-card px-3 py-2.5 text-xs space-y-1">
                        <div className="flex flex-wrap items-center justify-between gap-2">
                          <span className="font-mono text-foreground">
                            {h.capability} · {h.selectedAgentId}@v{h.selectedAgentVersion}
                          </span>
                          <StatusBadge status={h.status} />
                        </div>
                        {h.error && <div className="text-danger-text break-words">{h.error}</div>}
                      </div>
                    ))}
                  </div>
                )}
              </div>

              {detail.result?.merged && (
                <div className="space-y-1.5">
                  <div className="font-mono text-[10px] uppercase tracking-[0.12em] text-muted-foreground">
                    Merged Output
                  </div>
                  <pre className="rounded-md border border-border bg-secondary/50 p-3 text-[11px] font-mono overflow-x-auto max-h-64 text-foreground">
                    {JSON.stringify(detail.result.merged, null, 2)}
                  </pre>
                </div>
              )}
            </div>
          )}
        </div>
      </div>
    </div>
  );
}

