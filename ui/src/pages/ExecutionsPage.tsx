import { useWsContext } from '@/context/WsContext';
import { useWorkflowStore } from '@/store/useWorkflowStore';
import { useCallback, useEffect, useRef, useState } from 'react';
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
} from 'lucide-react';
import api from '@/api/client';
import { cn } from '@/lib/utils';
import { getExecutionEvents } from '@/lib/executionEvents';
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

export default function ExecutionsPage() {
  const [params] = useSearchParams();
  const runId = params.get('run');
  const { events, isConnected } = useWsContext();
  const { providers, fetchProviders } = useWorkflowStore();
  const [approving, setApproving] = useState<string | null>(null);
  const [approvals, setApprovals] = useState<Approval[]>([]);
  const [approvalNotes, setApprovalNotes] = useState<Record<string, string>>({});
  const [uncertainEffects, setUncertainEffects] = useState<ActionEffect[]>([]);
  const [effectRefs, setEffectRefs] = useState<Record<string, string>>({});
  const [effectReasons, setEffectReasons] = useState<Record<string, string>>({});
  const [resolving, setResolving] = useState<string | null>(null);
  const [approvalError, setApprovalError] = useState<string | null>(null);
  const [sessionRole, setSessionRole] = useState<string>('');
  const [filter, setFilter] = useState('');
  const [historyEvents, setHistoryEvents] = useState<WsEvent[]>([]);
  const [historyError, setHistoryError] = useState<string | null>(null);
  const cursor = useRef<number | 'latest'>('latest');

  useEffect(() => {
    void fetchProviders();
    const controller = new AbortController();
    api.get<{ role: string }>('/session', { signal: controller.signal })
      .then(({ data }) => setSessionRole(data.role))
      .catch(() => {});
    return () => controller.abort();
  }, [fetchProviders]);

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
        if (!controller.signal.aborted) setHistoryError('Could not refresh execution history.');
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
    const [pendingRes, effectsRes] = await Promise.all([
      api.get<Approval[]>('/approvals', { signal }),
      api.get<ActionEffect[]>('/effects', { params: { status: 'UNCERTAIN' }, signal }),
    ]);
    if (!signal?.aborted) {
      setApprovals(pendingRes.data);
      setUncertainEffects(effectsRes.data);
    }
  }, []);

  useEffect(() => {
    const controller = new AbortController();
    let timer: ReturnType<typeof setTimeout>;
    const poll = async () => {
      try {
        await refreshApprovals(controller.signal);
      } catch (error) {
        if (!controller.signal.aborted) {
          setApprovalError(error instanceof Error ? error.message : 'Could not load pending approvals');
        }
      }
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
    setApprovalError(null);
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
      setApprovalError(error instanceof Error ? error.message : 'Approval decision failed');
    } finally {
      setApproving(null);
    }
  };

  const resolveEffect = async (effect: ActionEffect, resolution: 'applied' | 'not_applied') => {
    setResolving(effect.idempotencyKey);
    setApprovalError(null);
    try {
      await api.post(`/effects/${encodeURIComponent(effect.idempotencyKey)}/resolve`, {
        resolution,
        externalRef: effectRefs[effect.idempotencyKey]?.trim() || undefined,
        reason: effectReasons[effect.idempotencyKey]?.trim() || undefined,
      });
      setUncertainEffects((current) => current.filter((item) => item.idempotencyKey !== effect.idempotencyKey));
    } catch (error) {
      setApprovalError(error instanceof Error ? error.message : 'Could not resolve uncertain action');
    } finally {
      setResolving(null);
    }
  };

  const getEventIcon = (type: string) => {
    if (type.includes('STARTED')) return <PlayCircle size={14} className="text-blue-500" />;
    if (type.includes('COMPLETED')) return <CheckCircle2 size={14} className="text-green-500" />;
    if (type.includes('FAILED')) return <XCircle size={14} className="text-red-500" />;
    if (type.includes('APPROVAL') || type.includes('WAITING')) return <AlertTriangle size={14} className="text-amber-500" />;
    return <Activity size={14} className="text-muted-foreground" />;
  };

  const getEventColor = (type: string) => {
    if (type.includes('STARTED')) return 'border-blue-500/20 bg-blue-500/5';
    if (type.includes('COMPLETED')) return 'border-green-500/20 bg-green-500/5';
    if (type.includes('FAILED')) return 'border-red-500/20 bg-red-500/5';
    if (type.includes('APPROVAL') || type.includes('WAITING')) return 'border-amber-500/20 bg-amber-500/5';
    return 'border-border bg-transparent';
  };

  const visibleApprovals = runId ? approvals.filter((approval) => approval.runId === runId) : approvals;
  const visibleEffects = runId ? uncertainEffects.filter((effect) => effect.runId === runId) : uncertainEffects;
  const { totalEvents, visibleEvents } = getExecutionEvents(historyEvents, events, filter);

  const getPayload = (payload: unknown): Record<string, unknown> => {
    if (!payload || typeof payload !== 'object') return {};
    return payload as Record<string, unknown>;
  };

  return (
    <div className="p-6 max-w-[1600px] mx-auto space-y-4">
      <div className="flex flex-col sm:flex-row justify-between items-start sm:items-center gap-4">
        <div>
          <h1 className="text-xl font-bold text-foreground">Execution Monitor</h1>
          <p className="text-sm text-muted-foreground">
            Real-time log streaming and workflow orchestration trace.
          </p>
        </div>
        <div className="flex items-center gap-3">
          <div
            className={cn(
              'flex items-center gap-2 px-2.5 py-1 rounded border text-xs font-semibold',
              isConnected
                ? 'bg-green-500/10 border-green-500/20 text-green-600'
                : 'bg-red-500/10 border-red-500/20 text-red-600'
            )}
          >
            <div
              className={cn(
                'w-1.5 h-1.5 rounded-full',
                isConnected ? 'bg-green-500 animate-pulse' : 'bg-red-500'
              )}
            />
            {isConnected ? 'LIVE STREAM' : 'DISCONNECTED'}
          </div>
        </div>
      </div>

      <ExecutionHistory />

      {historyError && <p role="alert" className="text-xs text-red-600">{historyError}</p>}

      {approvalError && (
        <div className="bg-red-500/10 border border-red-500/20 text-red-600 px-4 py-2 rounded text-xs flex items-center gap-2">
          <XCircle size={14} />
          {approvalError}
        </div>
      )}

      {visibleApprovals.length > 0 && (
        <section className="rounded-lg border border-amber-500/30 bg-card p-4 space-y-3">
          <h2 className="flex items-center gap-2 text-sm font-semibold">
            <ShieldCheck size={16} /> Pending approvals
          </h2>
          {sessionRole && !['owner', 'approver'].includes(sessionRole) && (
            <p role="note" className="rounded border border-amber-500/30 bg-amber-500/10 px-3 py-1.5 text-xs text-amber-800 dark:text-amber-300">
              Your role ({sessionRole}) is read-only for approvals. Approving or rejecting requires the approver or owner role.
            </p>
          )}
          {visibleApprovals.map((approval) => (
            <div key={approval.id} className="rounded border border-border p-3 space-y-2 text-xs">
              <div className="flex flex-wrap items-start justify-between gap-3">
                <div className="space-y-1 min-w-0">
                  <div className="flex flex-wrap items-center gap-2 text-sm">
                    <span className="font-medium">{approval.taskName}</span>
                    {approval.category && (
                      <span className="rounded bg-amber-500/15 px-1.5 py-0.5 text-[10px] font-semibold uppercase text-amber-700 dark:text-amber-400">
                        {approval.category}
                      </span>
                    )}
                    {approval.operation && <span className="font-mono text-xs text-foreground">{approval.operation}</span>}
                    <span className="text-xs text-muted-foreground">{approval.workflowId}</span>
                  </div>
                  <div className="flex flex-wrap gap-x-4 gap-y-1 text-muted-foreground">
                    {approval.destination && <span>Destination: <span className="font-mono text-foreground">{approval.destination}</span></span>}
                    {approval.scope && <span>Scope: <span className="font-mono text-foreground">{approval.scope}</span></span>}
                    {approval.requestedBy && <span>Requested by: {approval.requestedBy}</span>}
                    {approval.expiresAt && <span>Expires: {new Date(approval.expiresAt).toLocaleString()}</span>}
                  </div>
                </div>
                <div className="flex gap-2 shrink-0">
                  <button disabled={approving !== null} onClick={() => decide(approval, 'reject')} className="rounded border px-2.5 py-1 text-xs">Reject</button>
                  <button disabled={approving !== null} onClick={() => decide(approval, 'approve')} className="rounded bg-amber-500 px-2.5 py-1 text-xs font-medium text-amber-950">Approve</button>
                </div>
              </div>
              {approval.preview && (
                <pre className="overflow-auto rounded bg-muted p-2 font-mono text-[11px] whitespace-pre-wrap break-all">{approval.preview}</pre>
              )}
              <div className="flex flex-wrap items-center gap-2">
                <input
                  type="text"
                  placeholder="Optional decision note..."
                  aria-label={`Decision note for ${approval.taskName}`}
                  value={approvalNotes[approval.id] ?? ''}
                  onChange={(e) => setApprovalNotes((current) => ({ ...current, [approval.id]: e.target.value }))}
                  className="h-7 flex-1 min-w-[180px] rounded border border-border bg-background px-2 text-xs"
                />
                {approval.paramDigest && (
                  <span className="font-mono text-[10px] text-muted-foreground">digest {approval.paramDigest.slice(0, 12)}</span>
                )}
              </div>
            </div>
          ))}
        </section>
      )}

      {visibleEffects.length > 0 && (
        <section className="rounded-lg border border-red-500/30 bg-card p-4 space-y-3">
          <h2 className="flex items-center gap-2 text-sm font-semibold">
            <AlertTriangle size={16} className="text-red-500" /> Uncertain actions requiring review
          </h2>
          {visibleEffects.map((effect) => (
            <div key={effect.idempotencyKey} className="rounded border border-border p-3 space-y-2 text-xs">
              <div className="flex flex-wrap items-center gap-2">
                <span className="rounded bg-red-500/15 px-1.5 py-0.5 text-[10px] font-semibold uppercase text-red-600">{effect.category}</span>
                <span className="font-mono font-medium">{effect.operation}</span>
                {effect.destination && <span className="text-muted-foreground">→ {effect.destination}</span>}
                <span className="text-muted-foreground">attempts: {effect.attempts}</span>
              </div>
              {effect.error && <p className="text-red-600 break-words">{effect.error}</p>}
              <div className="flex flex-wrap items-center gap-2">
                <input
                  type="text"
                  placeholder="External reference (optional)"
                  value={effectRefs[effect.idempotencyKey] ?? ''}
                  onChange={(e) => setEffectRefs((current) => ({ ...current, [effect.idempotencyKey]: e.target.value }))}
                  className="h-7 rounded border border-border bg-background px-2 text-xs"
                />
                <input
                  type="text"
                  placeholder="Verification note"
                  value={effectReasons[effect.idempotencyKey] ?? ''}
                  onChange={(e) => setEffectReasons((current) => ({ ...current, [effect.idempotencyKey]: e.target.value }))}
                  className="h-7 flex-1 min-w-[160px] rounded border border-border bg-background px-2 text-xs"
                />
                <button disabled={resolving !== null} onClick={() => resolveEffect(effect, 'not_applied')} className="rounded border px-2.5 py-1 text-xs">Mark not applied</button>
                <button disabled={resolving !== null} onClick={() => resolveEffect(effect, 'applied')} className="rounded bg-primary px-2.5 py-1 text-xs text-primary-foreground">Mark applied</button>
              </div>
            </div>
          ))}
        </section>
      )}

      <div className="grid grid-cols-1 lg:grid-cols-4 gap-4">
        {/* Main Logs Area */}
        <div className="lg:col-span-3 bg-card border border-border rounded-lg shadow-sm flex flex-col h-[700px]">
          <div className="h-10 border-b border-border flex items-center px-3 gap-2 bg-muted/30 shrink-0">
            <Terminal size={14} className="text-muted-foreground" />
            <span className="text-xs font-semibold uppercase tracking-wider text-muted-foreground">Event Trace</span>
            <div className="ml-auto flex items-center gap-2">
              <div className="relative">
                <Search size={12} className="absolute left-2 top-1.5 text-muted-foreground" />
                <input
                  type="text"
                  placeholder="Filter events..."
                  value={filter}
                  onChange={(e) => setFilter(e.target.value)}
                  className="h-6 bg-background border border-border rounded text-xs pl-6 pr-2 focus:outline-none focus:ring-1 focus:ring-primary w-48"
                />
              </div>
            </div>
          </div>

          <div className="flex-1 overflow-y-auto font-mono text-xs bg-[#0d1117] text-[#e6edf3]">
            {visibleEvents.length === 0 ? (
              <div className="p-8 text-center text-muted-foreground flex flex-col items-center gap-2 h-full justify-center opacity-50">
                <Clock size={24} />
                <span>
                  {isConnected
                    ? 'Waiting for execution events...'
                    : 'WebSocket disconnected — reconnecting...'}
                </span>
              </div>
            ) : (
              <div className="divide-y divide-white/5">
                {visibleEvents.map((event, i) => {
                  const payload = getPayload(event.payload);
                  return (
                    <div key={i} className={cn('p-2 hover:bg-white/5 transition-colors border-l-2', getEventColor(event.type))}>
                      <div className="flex items-start gap-3">
                        <div className="w-24 shrink-0 text-muted-foreground text-[10px]">
                          {new Date(event.timestamp).toLocaleTimeString()}
                        </div>
                        <div className="flex-1 min-w-0">
                          <div className="flex items-center gap-2 mb-1">
                            {getEventIcon(event.type)}
                            <span
                              className={cn(
                                'font-bold uppercase tracking-tight',
                                event.type.includes('FAILED') ? 'text-red-400' : 'text-blue-400'
                              )}
                            >
                              {event.type}
                            </span>
                          </div>
                          <div className="text-[#8b949e] break-all p-1 rounded font-mono text-[11px]">
                            {JSON.stringify(payload, null, 2)}
                          </div>

                        </div>
                      </div>
                    </div>
                  );
                })}
              </div>
            )}
          </div>
        </div>

        {/* Sidebar Summary */}
        <div className="space-y-4">
          <div className="bg-card border border-border rounded-lg shadow-sm p-4">
            <h3 className="text-xs font-semibold uppercase tracking-wider text-muted-foreground mb-3 flex items-center gap-2">
              <Activity size={14} /> Real-time Feed
            </h3>
            <div className="space-y-4">
              <div>
                <div className="text-xs text-muted-foreground mb-1">WebSocket Status</div>
                <div className={cn('text-xs font-bold', isConnected ? 'text-green-600' : 'text-red-600')}>
                  {isConnected ? 'CONNECTED' : 'DISCONNECTED'}
                </div>
              </div>
              <div>
                <div className="text-xs text-muted-foreground mb-1">Total Session Events</div>
                <div className="text-xl font-bold text-foreground">{totalEvents}</div>
              </div>
              <div>
                <div className="text-xs text-muted-foreground mb-1">Filtered</div>
                <div className="text-xl font-bold text-foreground">{visibleEvents.length}</div>
              </div>
            </div>
          </div>

          <div className="bg-card border border-border rounded-lg shadow-sm p-4">
            <h4 className="text-xs font-semibold uppercase tracking-wider text-muted-foreground mb-3 flex items-center gap-2">
              <CheckCircle2 size={14} /> Configured Providers
            </h4>
            <div className="space-y-2">
              {providers.isLoading ? (
                <div className="flex justify-center py-2">
                  <Loader2 size={14} className="animate-spin text-muted-foreground" />
                </div>
              ) : providers.data.length === 0 ? (
                <div className="text-xs text-muted-foreground italic">No providers configured</div>
              ) : (
                providers.data.map((p) => (
                  <div key={p.name} className="flex items-center justify-between text-xs">
                    <span className="text-muted-foreground capitalize">{p.name}</span>
                    <span className="font-semibold text-secondary-foreground bg-secondary px-1.5 py-0.5 rounded text-[10px]">
                      {p.models.length} models
                    </span>
                  </div>
                ))
              )}
            </div>
          </div>
        </div>
      </div>
    </div>
  );
}
