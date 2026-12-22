import { useWsContext } from '@/context/WsContext';
import { useWorkflowStore } from '@/store/useWorkflowStore';
import { useSession } from '@/context/SessionContext';
import { getCapabilities } from '@/lib/permissions';
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { useSearchParams } from 'react-router-dom';
import {
  Activity,
  CheckCircle2,
  XCircle,
  Clock,
  ShieldCheck,
  PlayCircle,
  Search,
  Terminal,
  AlertTriangle,
  Loader2,
  Copy,
  Check,
  ChevronDown,
  ChevronRight,
  Pause,
  Play,
} from 'lucide-react';
import api from '@/api/client';
import { cn } from '@/lib/utils';
import {
  filterExecutionEvents,
  getScopedExecutionEvents,
  mergeExecutionEvents,
} from '@/lib/executionEvents';
import { PageHeader, StatusBadge, ErrorAlert } from '@/components/ui/primitives';
import { ExecutionHistory } from './ExecutionHistory';
import type { WsEvent } from '@/hooks/useWebSocket';

interface Approval {
  id: string;
  runId: string;
  workflowId: string;
  taskId: string;
  taskName: string;
  category?: string;
  operation?: string;
  destination?: string;
  scope?: string;
  preview?: string;
  paramDigest?: string;
  requestedBy?: string;
  expiresAt?: string;
}

interface ActionEffect {
  idempotencyKey: string;
  runId: string;
  workflowId: string;
  taskId: string;
  category: string;
  operation: string;
  destination?: string;
  scope?: string;
  status: string;
  externalRef?: string;
  error?: string;
  attempts: number;
}

const EVENT_CATS = ['ALL', 'FAILED', 'COMPLETED', 'STARTED', 'APPROVAL'] as const;

export default function ExecutionsPage() {
  const [params] = useSearchParams();
  const runId = params.get('run');
  const { role } = useSession();
  const caps = getCapabilities(role);
  const canApprove = !role || caps.canApprove;

  const { events, isConnected } = useWsContext();
  const { providers, fetchProviders } = useWorkflowStore();
  const [approving, setApproving] = useState<string | null>(null);
  const [approvals, setApprovals] = useState<Approval[]>([]);
  const [approvalNotes, setApprovalNotes] = useState<Record<string, string>>({});
  const [uncertainEffects, setUncertainEffects] = useState<ActionEffect[]>([]);
  const [effectRefs, setEffectRefs] = useState<Record<string, string>>({});
  const [effectReasons, setEffectReasons] = useState<Record<string, string>>({});
  const [resolving, setResolving] = useState<string | null>(null);

  // Separate poll outage errors from explicit mutation errors (UI-05)
  const [approvalsFetchError, setApprovalsFetchError] = useState<string | null>(null);
  const [effectsFetchError, setEffectsFetchError] = useState<string | null>(null);
  const [mutationError, setMutationError] = useState<string | null>(null);

  const [filter, setFilter] = useState('');
  const [eventCat, setEventCat] = useState<(typeof EVENT_CATS)[number]>('ALL');
  const [historyEvents, setHistoryEvents] = useState<WsEvent[]>([]);
  const [historyError, setHistoryError] = useState<string | null>(null);
  const [runTrace, setRunTrace] = useState<{ runId: string; events: WsEvent[] } | null>(null);

  // Scope & pause state keyed to runId so route transitions cleanly reset (UI-04)
  const [scopeOverride, setScopeOverride] = useState<{ runId: string | null; scope: 'run' | 'workspace' } | null>(null);
  const traceScope: 'run' | 'workspace' =
    runId && scopeOverride?.runId === runId ? scopeOverride.scope : (runId ? 'run' : 'workspace');
  const scopeKey = `${runId ?? 'all'}:${traceScope}`;
  const [pauseState, setPauseState] = useState<{ key: string; frozen: WsEvent[] } | null>(null);
  const paused = pauseState?.key === scopeKey;
  const [expandedState, setExpandedState] = useState<{ key: string; map: Record<string, boolean> }>({ key: scopeKey, map: {} });
  const expandedPayloads = expandedState.key === scopeKey ? expandedState.map : {};
  const [allExpanded, setAllExpanded] = useState(true);
  const [copiedEventId, setCopiedEventId] = useState<string | null>(null);
  const cursor = useRef<number | 'latest'>('latest');

  useEffect(() => {
    void fetchProviders();
  }, [fetchProviders]);

  const handleRunTraceEvents = useCallback((rid: string, evs: WsEvent[]) => {
    setRunTrace({ runId: rid, events: evs });
  }, []);

  useEffect(() => {
    const controller = new AbortController();
    let timer: ReturnType<typeof setTimeout>;
    const backfill = async () => {
      try {
        let more: boolean;
        do {
          const { data } = await api.get<{ events: WsEvent[]; cursor: number; more: boolean; reset?: boolean }>('/events', {
            params: { cursor: cursor.current },
            signal: controller.signal,
          });
          if (controller.signal.aborted) return;
          cursor.current = data.cursor;
          more = data.more;
          setHistoryEvents((current) => [...(data.reset ? [] : current), ...data.events].slice(-500));
        } while (more);
        setHistoryError(null);
      } catch {
        if (!controller.signal.aborted) setHistoryError('Could not refresh workspace event history.');
      }
      if (!controller.signal.aborted) timer = setTimeout(backfill, 5_000);
    };
    void backfill();
    return () => {
      controller.abort();
      clearTimeout(timer);
    };
  }, [isConnected]);

  const refreshApprovals = useCallback(async (signal?: AbortSignal) => {
    const [pendingResult, effectsResult] = await Promise.allSettled([
      api.get<Approval[]>('/approvals', { signal }),
      api.get<ActionEffect[]>('/effects', { params: { status: 'UNCERTAIN' }, signal }),
    ]);
    if (signal?.aborted) return;

    if (pendingResult.status === 'fulfilled') {
      setApprovals(Array.isArray(pendingResult.value.data) ? pendingResult.value.data : []);
      setApprovalsFetchError(null);
    } else {
      const err = pendingResult.reason;
      setApprovalsFetchError(err instanceof Error ? err.message : 'Could not load pending approvals');
    }

    if (effectsResult.status === 'fulfilled') {
      setUncertainEffects(Array.isArray(effectsResult.value.data) ? effectsResult.value.data : []);
      setEffectsFetchError(null);
    } else {
      const err = effectsResult.reason;
      setEffectsFetchError(err instanceof Error ? err.message : 'Could not load uncertain actions');
    }
  }, []);

  useEffect(() => {
    const controller = new AbortController();
    let timer: ReturnType<typeof setTimeout>;
    const poll = async () => {
      await refreshApprovals(controller.signal);
      if (!controller.signal.aborted) timer = setTimeout(poll, 2_000);
    };
    void poll();
    return () => {
      controller.abort();
      clearTimeout(timer);
    };
  }, [isConnected, refreshApprovals, runId]);

  const decide = async (approval: Approval, decision: 'approve' | 'reject') => {
    setApproving(approval.id);
    setMutationError(null);
    try {
      const workflowId = encodeURIComponent(approval.workflowId);
      const taskId = encodeURIComponent(approval.taskId);
      const reason = approvalNotes[approval.id]?.trim() || undefined;
      await api.post(`/workflows/${workflowId}/tasks/${taskId}/${decision}`, {
        approvalId: approval.id,
        paramDigest: approval.paramDigest,
        reason,
      });
      setApprovals((current) => current.filter((item) => item.id !== approval.id));
    } catch (error) {
      setMutationError(error instanceof Error ? error.message : 'Approval decision failed');
    } finally {
      setApproving(null);
    }
  };

  const resolveEffect = async (effect: ActionEffect, resolution: 'applied' | 'not_applied') => {
    setResolving(effect.idempotencyKey);
    setMutationError(null);
    try {
      await api.post(`/effects/${encodeURIComponent(effect.idempotencyKey)}/resolve`, {
        resolution,
        externalRef: effectRefs[effect.idempotencyKey]?.trim() || undefined,
        reason: effectReasons[effect.idempotencyKey]?.trim() || undefined,
      });
      setUncertainEffects((current) => current.filter((item) => item.idempotencyKey !== effect.idempotencyKey));
    } catch (error) {
      setMutationError(error instanceof Error ? error.message : 'Could not resolve uncertain action');
    } finally {
      setResolving(null);
    }
  };

  const getEventIcon = (type: string) => {
    if (type.includes('STARTED')) return <PlayCircle size={13} className="text-info-text shrink-0" />;
    if (type.includes('COMPLETED')) return <CheckCircle2 size={13} className="text-success-text shrink-0" />;
    if (type.includes('FAILED')) return <XCircle size={13} className="text-danger-text shrink-0" />;
    if (type.includes('APPROVAL') || type.includes('WAITING')) return <AlertTriangle size={13} className="text-warning-text shrink-0" />;
    return <Activity size={13} className="text-console-muted shrink-0" />;
  };

  const getEventBorder = (type: string) => {
    if (type.includes('STARTED')) return 'border-l-info-text';
    if (type.includes('COMPLETED')) return 'border-l-success-text';
    if (type.includes('FAILED')) return 'border-l-danger-text';
    if (type.includes('APPROVAL') || type.includes('WAITING')) return 'border-l-warning-text';
    return 'border-l-border';
  };

  const visibleApprovals = runId ? approvals.filter((approval) => approval.runId === runId) : approvals;
  const visibleEffects = runId ? uncertainEffects.filter((effect) => effect.runId === runId) : uncertainEffects;

  // Unfiltered merged events for active scope (UI-04)
  const liveUnfiltered = useMemo(() => {
    if (traceScope === 'run' && runId) {
      const persisted = runTrace?.runId === runId ? runTrace.events : [];
      return getScopedExecutionEvents(persisted, events, runId);
    }
    return mergeExecutionEvents(historyEvents, events, false);
  }, [traceScope, runId, runTrace, events, historyEvents]);

  // Freeze UNFILTERED snapshot on pause so search/category changes still work! (UI-04)
  const activeSnapshot = paused && pauseState ? pauseState.frozen : liveUnfiltered;
  const visibleEvents = useMemo(
    () => filterExecutionEvents(activeSnapshot, filter, eventCat),
    [activeSnapshot, filter, eventCat],
  );

  const togglePause = () => {
    if (paused) setPauseState(null);
    else setPauseState({ key: scopeKey, frozen: liveUnfiltered });
  };

  const toggleEventExpanded = (evKey: string, nextOpen: boolean) => {
    setExpandedState((cur) => ({
      key: scopeKey,
      map: { ...(cur.key === scopeKey ? cur.map : {}), [evKey]: nextOpen },
    }));
  };

  const copyPayload = async (id: string, payload: Record<string, unknown>) => {
    try {
      await navigator.clipboard.writeText(JSON.stringify(payload, null, 2));
      setCopiedEventId(id);
      setTimeout(() => setCopiedEventId((cur) => (cur === id ? null : cur)), 1500);
    } catch {
      // ignore clipboard restrictions
    }
  };

  const getPayload = (payload: unknown): Record<string, unknown> => {
    if (!payload || typeof payload !== 'object') return {};
    return payload as Record<string, unknown>;
  };

  return (
    <div className="px-4 sm:px-8 py-7 max-w-[1480px] w-full mx-auto space-y-6 animate-rise">
      <PageHeader
        eyebrow="RUNTIME / TELEMETRY & REVIEW"
        title="Execution Monitor"
        description="Review gated side effects, inspect durable run histories, and trace live workspace events side by side."
        actions={
          <div
            className={cn(
              'inline-flex items-center gap-2 px-3 py-1.5 rounded-sm border font-mono text-[10px] font-medium uppercase tracking-[0.12em] shadow-[var(--shadow-card)]',
              isConnected
                ? 'bg-success-bg border-success-border text-success-text'
                : 'bg-danger-bg border-danger-border text-danger-text',
            )}
          >
            <span className={cn('w-1.5 h-1.5 rounded-full', isConnected ? 'bg-success-text animate-pulse' : 'bg-danger-text')} />
            {isConnected ? 'LIVE STREAM' : 'DISCONNECTED'}
          </div>
        }
      />

      {historyError && traceScope === 'workspace' && <ErrorAlert message={historyError} />}
      {approvalsFetchError && (
        <ErrorAlert
          title="Approval feed temporarily unavailable"
          message={approvalsFetchError}
          onRetry={() => void refreshApprovals()}
        />
      )}
      {effectsFetchError && (
        <ErrorAlert
          title="Uncertain-actions feed unavailable"
          message={effectsFetchError}
          onRetry={() => void refreshApprovals()}
        />
      )}
      {mutationError && <ErrorAlert title="Decision failed" message={mutationError} />}

      {/* Signed Review Tickets (Approvals + Uncertain Effects) */}
      {visibleApprovals.length > 0 && (
        <section className="editorial-card-static border-warning-border border-l-4 border-l-gold overflow-hidden">
          <div className="px-5 py-3.5 border-b border-warning-border/70 bg-warning-bg/70 flex flex-wrap items-center justify-between gap-3">
            <h2 className="flex items-center gap-2.5 font-display text-lg font-medium text-foreground">
              <span className="w-7 h-7 rounded-sm bg-card border border-warning-border flex items-center justify-center text-warning-text shadow-2xs">
                <ShieldCheck size={15} />
              </span>
              Pending approvals ({visibleApprovals.length})
            </h2>
            <span className="font-mono text-[10px] uppercase tracking-[0.14em] text-warning-text border border-warning-border bg-card/70 px-2 py-0.5 rounded-sm">
              Action Required
            </span>
          </div>
          <div className="p-4 sm:p-5 space-y-4">
            {!canApprove && (
              <p role="note" className="rounded-sm border border-warning-border bg-warning-bg px-3.5 py-2.5 text-xs text-warning-text">
                Your role ({role || 'reader'}) is read-only for approvals. Approving or rejecting requires the approver or owner role.
              </p>
            )}
            <div className="space-y-3">
              {visibleApprovals.map((approval) => (
                <div key={approval.id} className="rounded-md border border-border bg-background/70 p-4 space-y-3 text-xs shadow-[inset_0_1px_0_rgba(255,255,255,0.4)]">
                  <div className="flex flex-wrap items-start justify-between gap-4">
                    <div className="space-y-1.5 flex-1 min-w-0">
                      <div className="flex flex-wrap items-center gap-2 text-sm">
                        <span className="font-display text-lg font-medium text-foreground">{approval.taskName}</span>
                        {approval.category && <StatusBadge tone="warning">{approval.category}</StatusBadge>}
                        {approval.operation && <span className="font-mono text-[11px] px-1.5 py-0.5 rounded-sm bg-card border border-border text-foreground">{approval.operation}</span>}
                        <span className="font-mono text-[11px] text-muted-foreground">{approval.workflowId}</span>
                      </div>
                      <div className="flex flex-wrap gap-2 text-[11px] text-muted-foreground">
                        {approval.destination && (
                          <span className="px-2 py-0.5 rounded-sm bg-card border border-border">
                            Destination: <span className="font-mono text-foreground">{approval.destination}</span>
                          </span>
                        )}
                        {approval.scope && (
                          <span className="px-2 py-0.5 rounded-sm bg-card border border-border">
                            Scope: <span className="font-mono text-foreground">{approval.scope}</span>
                          </span>
                        )}
                        {approval.requestedBy && (
                          <span className="px-2 py-0.5 rounded-sm bg-card border border-border">
                            Requested by: <span className="text-foreground font-medium">{approval.requestedBy}</span>
                          </span>
                        )}
                        {approval.expiresAt && (
                          <span className="px-2 py-0.5 rounded-sm bg-card border border-border tabular-nums">
                            Expires: {new Date(approval.expiresAt).toLocaleString()}
                          </span>
                        )}
                      </div>
                    </div>
                    {canApprove && (
                      <div className="flex gap-2 shrink-0">
                        <button
                          type="button"
                          disabled={approving !== null}
                          onClick={() => void decide(approval, 'reject')}
                          className="rounded-md border border-border-strong bg-card px-3.5 py-1.5 text-xs font-medium text-foreground hover:bg-danger-bg hover:text-danger-text hover:border-danger-border transition-colors disabled:opacity-50 shadow-2xs"
                        >
                          Reject
                        </button>
                        <button
                          type="button"
                          disabled={approving !== null}
                          onClick={() => void decide(approval, 'approve')}
                          className="btn-primary rounded-md bg-primary px-3.5 py-1.5 text-xs font-medium text-primary-foreground hover:bg-primary-hover transition-all disabled:opacity-50"
                        >
                          Approve
                        </button>
                      </div>
                    )}
                  </div>
                  {approval.preview && (
                    <pre className="overflow-auto rounded-sm border border-console-border bg-console-bg text-console-fg p-3.5 font-mono text-[11px] whitespace-pre-wrap break-all shadow-[inset_0_1px_3px_rgba(25,23,20,0.06)]">
                      {approval.preview}
                    </pre>
                  )}
                  <div className="flex flex-wrap items-center gap-2">
                    <input
                      type="text"
                      disabled={!canApprove}
                      placeholder="Optional decision note..."
                      aria-label={`Decision note for ${approval.taskName}`}
                      value={approvalNotes[approval.id] ?? ''}
                      onChange={(e) => setApprovalNotes((current) => ({ ...current, [approval.id]: e.target.value }))}
                      className="h-8 flex-1 min-w-[200px] rounded-md border border-input bg-card px-3 text-xs text-foreground placeholder:text-muted-foreground focus:outline-none focus:border-primary focus:ring-2 focus:ring-primary/20 disabled:opacity-60"
                    />
                    {approval.paramDigest && (
                      <span className="font-mono text-[10px] text-warning-text bg-gold-soft px-2.5 py-1 rounded-sm border border-gold-border">
                        digest {approval.paramDigest.slice(0, 12)}
                      </span>
                    )}
                  </div>
                </div>
              ))}
            </div>
          </div>
        </section>
      )}

      {visibleEffects.length > 0 && (
        <section className="editorial-card-static border-danger-border border-l-4 border-l-danger-text overflow-hidden">
          <div className="px-5 py-3.5 border-b border-danger-border/70 bg-danger-bg/60">
            <h2 className="flex items-center gap-2 font-display text-lg font-medium text-foreground">
              <AlertTriangle size={16} className="text-danger-text" />
              Uncertain actions requiring review ({visibleEffects.length})
            </h2>
          </div>
          <div className="p-4 sm:p-5 space-y-3">
            {visibleEffects.map((effect) => (
              <div key={effect.idempotencyKey} className="rounded-md border border-border bg-background/70 p-4 space-y-2.5 text-xs">
                <div className="flex flex-wrap items-center gap-2">
                  <StatusBadge tone="danger">{effect.category}</StatusBadge>
                  <span className="font-mono font-semibold text-foreground">{effect.operation}</span>
                  {effect.destination && <span className="text-muted-foreground font-mono">→ {effect.destination}</span>}
                  <span className="font-mono text-muted-foreground tabular-nums ml-auto">attempts: {effect.attempts}</span>
                </div>
                {effect.error && <p className="text-danger-text break-words">{effect.error}</p>}
                {canApprove && (
                  <div className="flex flex-wrap items-center gap-2">
                    <input
                      type="text"
                      aria-label={`External reference for ${effect.operation}`}
                      placeholder="External reference (optional)"
                      value={effectRefs[effect.idempotencyKey] ?? ''}
                      onChange={(e) => setEffectRefs((current) => ({ ...current, [effect.idempotencyKey]: e.target.value }))}
                      className="h-8 rounded-md border border-input bg-card px-2.5 text-xs"
                    />
                    <input
                      type="text"
                      aria-label={`Verification note for ${effect.operation}`}
                      placeholder="Verification note"
                      value={effectReasons[effect.idempotencyKey] ?? ''}
                      onChange={(e) => setEffectReasons((current) => ({ ...current, [effect.idempotencyKey]: e.target.value }))}
                      className="h-8 flex-1 min-w-[160px] rounded-md border border-input bg-card px-2.5 text-xs"
                    />
                    <button
                      type="button"
                      disabled={resolving !== null}
                      onClick={() => void resolveEffect(effect, 'not_applied')}
                      className="rounded-md border border-border-strong bg-card px-3 py-1.5 text-xs font-medium hover:bg-secondary disabled:opacity-50"
                    >
                      Mark not applied
                    </button>
                    <button
                      type="button"
                      disabled={resolving !== null}
                      onClick={() => void resolveEffect(effect, 'applied')}
                      className="btn-primary rounded-md bg-primary px-3 py-1.5 text-xs font-medium text-primary-foreground hover:bg-primary-hover disabled:opacity-50"
                    >
                      Mark applied
                    </button>
                  </div>
                )}
              </div>
            ))}
          </div>
        </section>
      )}

      {/* True Side-by-Side Master-Detail Workbench */}
      <div className="grid grid-cols-1 xl:grid-cols-12 gap-6 items-start">
        <div className="xl:col-span-5 space-y-5">
          <ExecutionHistory onTraceEvents={handleRunTraceEvents} />

          <div className="editorial-card-static overflow-hidden">
            <div className="px-4 py-3 border-b border-border bg-secondary/50 flex items-center justify-between">
              <h4 className="font-mono text-[10px] uppercase tracking-[0.12em] text-foreground flex items-center gap-1.5 font-semibold">
                <CheckCircle2 size={12} className="text-success-text" /> Configured Providers
              </h4>
              <span className="font-mono text-[10px] text-muted-foreground tabular-nums">
                {providers.data.length}
              </span>
            </div>
            <div className="p-4">
              {providers.isLoading ? (
                <div className="flex justify-center py-2"><Loader2 size={14} className="animate-spin text-primary" /></div>
              ) : providers.data.length === 0 ? (
                <p className="text-xs text-muted-foreground">No providers configured</p>
              ) : (
                <div className="divide-y divide-border text-xs">
                  {providers.data.map((p) => (
                    <div key={p.name} className="py-2.5 first:pt-0 last:pb-0 flex items-center justify-between">
                      <span className="capitalize font-medium text-foreground">{p.name}</span>
                      <span className="font-mono text-[10px] text-foreground bg-secondary border border-border px-2 py-0.5 rounded-sm tabular-nums">
                        {p.models.length} models
                      </span>
                    </div>
                  ))}
                </div>
              )}
            </div>
          </div>
        </div>

        {/* Live Structured Event Timeline */}
        <div className="xl:col-span-7 editorial-card-static overflow-hidden flex flex-col h-[680px]">
          <div className="border-b border-border px-4 py-3 flex flex-wrap items-center justify-between gap-2 bg-secondary/55 shrink-0">
            <div className="flex flex-wrap items-center gap-2">
              <span className="w-6 h-6 rounded-sm bg-accent border border-primary/25 text-primary flex items-center justify-center">
                <Terminal size={13} />
              </span>
              <span className="font-mono text-[11px] font-semibold uppercase tracking-[0.11em] text-foreground">
                Event Trace
              </span>
              <span className="font-mono text-[10px] text-muted-foreground bg-card border border-border px-1.5 py-0.5 rounded-sm tabular-nums">
                {visibleEvents.length}/{activeSnapshot.length}
              </span>
              {runId && (
                <div className="inline-flex rounded-sm border border-border bg-card overflow-hidden text-[10px] font-mono">
                  <button
                    type="button"
                    aria-pressed={traceScope === 'run'}
                    onClick={() => setScopeOverride({ runId, scope: 'run' })}
                    className={cn(
                      'px-2 py-0.5 transition-colors',
                      traceScope === 'run' ? 'bg-primary text-primary-foreground font-semibold' : 'text-muted-foreground hover:text-foreground',
                    )}
                  >
                    This run
                  </button>
                  <button
                    type="button"
                    aria-pressed={traceScope === 'workspace'}
                    onClick={() => setScopeOverride({ runId, scope: 'workspace' })}
                    className={cn(
                      'px-2 py-0.5 border-l border-border transition-colors',
                      traceScope === 'workspace' ? 'bg-primary text-primary-foreground font-semibold' : 'text-muted-foreground hover:text-foreground',
                    )}
                  >
                    Workspace live
                  </button>
                </div>
              )}
            </div>
            <div className="relative">
              <Search size={12} className="absolute left-2.5 top-2 text-muted-foreground" />
              <label htmlFor="event-trace-filter" className="sr-only">Filter events</label>
              <input
                id="event-trace-filter"
                type="text"
                placeholder="Filter events…"
                value={filter}
                onChange={(e) => setFilter(e.target.value)}
                className="h-7 bg-card border border-input rounded-md text-xs pl-7 pr-2.5 text-foreground placeholder:text-muted-foreground focus:outline-none focus:border-primary focus:ring-2 focus:ring-primary/20 w-44 sm:w-48"
              />
            </div>
          </div>

          <div className="px-4 py-2 border-b border-border bg-card flex flex-wrap items-center justify-between gap-2 shrink-0">
            <div className="flex flex-wrap gap-1.5">
              {EVENT_CATS.map((cat) => {
                const dot =
                  cat === 'FAILED' ? 'bg-danger-text'
                  : cat === 'COMPLETED' ? 'bg-success-text'
                  : cat === 'STARTED' ? 'bg-info-text'
                  : cat === 'APPROVAL' ? 'bg-warning-text'
                  : 'bg-primary';
                return (
                  <button
                    key={cat}
                    type="button"
                    aria-pressed={eventCat === cat}
                    onClick={() => setEventCat(cat)}
                    className={cn(
                      'inline-flex items-center gap-1.5 px-2.5 py-0.5 rounded-sm font-mono text-[10px] uppercase tracking-[0.08em] border transition-all',
                      eventCat === cat
                        ? 'bg-accent text-accent-foreground border-primary/40 font-semibold shadow-2xs'
                        : 'bg-transparent text-muted-foreground border-border hover:text-foreground hover:bg-secondary',
                    )}
                  >
                    <span className={cn('w-1.5 h-1.5 rounded-full', dot)} aria-hidden="true" />
                    {cat}
                  </button>
                );
              })}
            </div>
            <div className="flex items-center gap-1.5">
              <button
                type="button"
                onClick={() => {
                  const next = !allExpanded;
                  setAllExpanded(next);
                  setExpandedState({ key: scopeKey, map: {} });
                }}
                className="font-mono text-[10px] uppercase tracking-wider px-2 py-0.5 rounded-sm border border-border bg-background text-muted-foreground hover:text-foreground hover:bg-secondary transition-colors"
              >
                {allExpanded ? 'Collapse JSON' : 'Expand JSON'}
              </button>
              <button
                type="button"
                aria-pressed={paused}
                onClick={togglePause}
                className={cn(
                  'inline-flex items-center gap-1 font-mono text-[10px] uppercase tracking-wider px-2 py-0.5 rounded-sm border transition-colors',
                  paused
                    ? 'bg-warning-bg text-warning-text border-warning-border font-semibold'
                    : 'bg-background text-muted-foreground border-border hover:text-foreground hover:bg-secondary',
                )}
              >
                {paused ? <Play size={10} /> : <Pause size={10} />}
                {paused
                  ? `Resume${pauseState && liveUnfiltered.length > pauseState.frozen.length ? ` (+${liveUnfiltered.length - pauseState.frozen.length})` : ''}`
                  : 'Pause'}
              </button>
            </div>
          </div>

          <div className="flex-1 overflow-y-auto font-mono text-xs bg-console-bg text-console-fg">
            {visibleEvents.length === 0 ? (
              <div className="p-8 text-center text-console-muted flex flex-col items-center gap-2 h-full justify-center">
                <Clock size={22} className="opacity-50" />
                <span className="font-sans text-xs">
                  {filter || eventCat !== 'ALL'
                    ? 'No events match your current filter.'
                    : traceScope === 'run' && runId
                      ? 'No events recorded for this run yet.'
                      : isConnected ? 'Waiting for execution events…' : 'WebSocket disconnected — reconnecting…'}
                </span>
              </div>
            ) : (
              <div className="divide-y divide-console-border">
                {visibleEvents.map((event, i) => {
                  const evKey = event.id || String(i);
                  const payload = getPayload(event.payload);
                  const hasPayload = Object.keys(payload).length > 0;
                  const isOpen = expandedPayloads[evKey] ?? allExpanded;
                  const eventTint =
                    event.type.includes('FAILED') ? 'bg-danger-bg/25'
                    : event.type.includes('COMPLETED') ? 'bg-success-bg/20'
                    : event.type.includes('APPROVAL') || event.type.includes('WAITING') ? 'bg-warning-bg/25'
                    : '';
                  return (
                    <div
                      key={evKey}
                      className={cn('px-4 py-3 hover:bg-secondary/50 transition-colors border-l-[3px]', getEventBorder(event.type), eventTint)}
                    >
                      <div className="flex items-start gap-3">
                        <div className="w-[74px] shrink-0 text-console-muted text-[10px] tabular-nums pt-0.5">
                          {new Date(event.timestamp).toLocaleTimeString()}
                        </div>
                        <div className="flex-1 min-w-0">
                          <div className="flex flex-wrap items-center gap-2 mb-1">
                            {getEventIcon(event.type)}
                            <span
                              className={cn(
                                'font-semibold uppercase tracking-tight text-[11px]',
                                event.type.includes('FAILED') ? 'text-danger-text'
                                : event.type.includes('COMPLETED') ? 'text-success-text'
                                : event.type.includes('APPROVAL') || event.type.includes('WAITING') ? 'text-warning-text'
                                : 'text-info-text',
                              )}
                            >
                              {event.type}
                            </span>
                            {event.taskId && (
                              <span className="text-[10px] text-foreground/80 bg-card border border-console-border px-1.5 py-0.5 rounded-sm truncate">
                                {event.taskId}
                              </span>
                            )}
                            {hasPayload && (
                              <div className="ml-auto flex items-center gap-1">
                                <button
                                  type="button"
                                  onClick={() => toggleEventExpanded(evKey, !isOpen)}
                                  className="inline-flex items-center gap-0.5 text-[10px] font-mono text-console-muted hover:text-foreground px-1.5 py-0.5 rounded-sm border border-transparent hover:border-console-border"
                                  aria-label={isOpen ? 'Collapse event payload' : 'Expand event payload'}
                                >
                                  {isOpen ? <ChevronDown size={11} /> : <ChevronRight size={11} />}
                                  JSON
                                </button>
                                <button
                                  type="button"
                                  onClick={() => void copyPayload(evKey, payload)}
                                  className="inline-flex items-center gap-1 text-[10px] font-mono text-console-muted hover:text-foreground px-1.5 py-0.5 rounded-sm border border-transparent hover:border-console-border"
                                  aria-label="Copy event JSON"
                                >
                                  {copiedEventId === evKey ? <Check size={10} className="text-success-text" /> : <Copy size={10} />}
                                  {copiedEventId === evKey ? 'Copied' : 'Copy'}
                                </button>
                              </div>
                            )}
                          </div>
                          {hasPayload && isOpen && (
                            <pre className="mt-1.5 rounded-sm border border-console-border/80 bg-card/60 px-2.5 py-2 text-console-muted break-all whitespace-pre-wrap font-mono text-[10.5px] leading-relaxed">
                              {JSON.stringify(payload, null, 2)}
                            </pre>
                          )}
                        </div>
                      </div>
                    </div>
                  );
                })}
              </div>
            )}
          </div>
        </div>
      </div>
    </div>
  );
}
