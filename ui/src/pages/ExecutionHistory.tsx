import { useEffect, useRef, useState } from 'react';
import { Link, useSearchParams } from 'react-router-dom';
import { Download, Clock, Loader2, RefreshCw } from 'lucide-react';
import api from '@/api/client';
import { downloadArtifact } from '@/lib/downloadArtifact';
import { StatusBadge, ErrorAlert } from '@/components/ui/primitives';
import type { Artifact, Task, Workflow } from '@/types';
import type { WsEvent } from '@/hooks/useWebSocket';

interface Run {
  id: string;
  workflowId: string;
  parentId?: string;
  status: string;
  error?: string;
  createdAt: string;
}

interface ApprovalSummary {
  id: string;
  taskId: string;
  status: string;
  category?: string;
  operation?: string;
  destination?: string;
  decidedBy?: string;
  decidedAt?: string;
  reason?: string;
  paramDigest?: string;
}

interface EffectSummary {
  idempotencyKey: string;
  taskId: string;
  category: string;
  operation: string;
  destination?: string;
  status: string;
  externalRef?: string;
  attempts: number;
  resolution?: string;
  resolvedBy?: string;
  resolutionReason?: string;
}

interface RunDetail extends Run {
  definition: { workflow: Workflow };
  tasks: Task[];
  attempts: Task[];
  artifacts: Artifact[];
  approvals: ApprovalSummary[];
}

interface RunAnalytics {
  durationMs?: number;
  estimatedUsd?: number;
  pricedCalls: number;
  unpricedCalls: number;
  models: Array<{
    provider: string;
    model: string;
    calls: number;
    inputTokens: number;
    outputTokens: number;
    p50Ms?: number;
    p95Ms?: number;
  }>;
}

interface TracePage {
  execution?: RunDetail;
  analytics?: RunAnalytics;
  events: WsEvent[];
  next?: string;
}

function isActive(run: Run) {
  return run.status === 'QUEUED' || run.status === 'RUNNING';
}

export function ExecutionHistory({
  onTraceEvents,
}: {
  onTraceEvents?: (runId: string, events: WsEvent[]) => void;
}) {
  const [params] = useSearchParams();
  const runId = params.get('run');
  const workflowId = params.get('workflow');
  const [list, setList] = useState<Run[]>([]);
  const [error, setError] = useState('');
  const [loading, setLoading] = useState(true);
  const [before, setBefore] = useState('');
  const [reloadTick, setReloadTick] = useState(0);

  useEffect(() => {
    if (runId) return;
    const controller = new AbortController();
    let next: ReturnType<typeof setTimeout>;
    async function refresh() {
      try {
        const { data } = await api.get<Run[]>('/executions', {
          params: { workflowId, before, limit: 30 },
          signal: controller.signal,
        });
        if (!controller.signal.aborted) {
          setList(data);
          setError('');
          setLoading(false);
        }
      } catch (err) {
        if (!controller.signal.aborted) {
          setError(err instanceof Error ? err.message : 'Could not load executions');
          setLoading(false);
        }
      }
      if (!controller.signal.aborted && before === '') next = setTimeout(refresh, 3_000);
    }
    void refresh();
    return () => {
      controller.abort();
      clearTimeout(next);
    };
  }, [workflowId, before, runId, reloadTick]);

  return (
    <section className="editorial-card-static overflow-hidden">
      <div className="px-5 py-3 border-b border-border bg-secondary/55 flex items-center justify-between gap-3">
        <h2 className="inline-flex items-center gap-2 font-mono text-[10px] uppercase tracking-[0.12em] font-semibold text-foreground">
          <span className="w-1.5 h-1.5 rounded-full bg-gold" aria-hidden="true" />
          Execution history
        </h2>
        {(runId || workflowId) && (
          <Link to="/executions" className="text-xs font-medium text-primary hover:underline">
            All executions
          </Link>
        )}
      </div>

      <div className="p-5 space-y-4">
        {!runId && error && (
          <ErrorAlert message={error} onRetry={() => setReloadTick((t) => t + 1)} />
        )}
        {runId ? (
          <RunDetails key={runId} runId={runId} onTraceEvents={onTraceEvents} />
        ) : (
          <>
            {loading && (
              <div className="flex items-center gap-2 text-xs text-muted-foreground py-4">
                <Loader2 size={14} className="animate-spin text-primary" /> Loading executions…
              </div>
            )}
            {!loading && !error && list.length === 0 && (
              <p className="text-xs text-muted-foreground py-4">No executions found.</p>
            )}
            {list.length > 0 && (
              <ul className="divide-y divide-border -mx-5 px-5">
                {list.map((run) => (
                  <li key={run.id}>
                    <Link
                      to={`?run=${encodeURIComponent(run.id)}`}
                      className="flex flex-wrap items-center gap-x-4 gap-y-1.5 py-2.5 text-xs hover:bg-secondary/40 -mx-2 px-2 rounded-md transition-colors"
                    >
                      <span className="font-semibold text-foreground">{run.workflowId}</span>
                      <StatusBadge status={run.status} />
                      <span className="text-muted-foreground tabular-nums inline-flex items-center gap-1">
                        <Clock size={11} />
                        {new Date(run.createdAt).toLocaleString()}
                      </span>
                      <span className="font-mono text-[11px] text-muted-foreground break-all ml-auto">
                        {run.id}
                      </span>
                    </Link>
                  </li>
                ))}
              </ul>
            )}
            {(before || list.length === 30) && (
              <div className="flex gap-3 text-xs pt-2 border-t border-border">
                {before && (
                  <button type="button" onClick={() => setBefore('')} className="font-medium text-primary hover:underline">
                    Newest
                  </button>
                )}
                {list.length === 30 && (
                  <button type="button" onClick={() => setBefore(list[29].id)} className="font-medium text-primary hover:underline">
                    Older executions
                  </button>
                )}
              </div>
            )}
          </>
        )}
      </div>
    </section>
  );
}

function RunDetails({
  runId,
  onTraceEvents,
}: {
  runId: string;
  onTraceEvents?: (runId: string, events: WsEvent[]) => void;
}) {
  const [run, setRun] = useState<RunDetail>();
  const [effects, setEffects] = useState<EffectSummary[]>([]);
  const [events, setEvents] = useState<WsEvent[]>([]);
  const [analytics, setAnalytics] = useState<RunAnalytics>();
  const [nextEvent, setNextEvent] = useState<string>();
  const [loadingEvents, setLoadingEvents] = useState(false);
  const [traceError, setTraceError] = useState('');
  const [effectsError, setEffectsError] = useState('');
  const [actionError, setActionError] = useState('');
  const [lastUpdated, setLastUpdated] = useState<string | null>(null);
  const [acting, setActing] = useState(false);
  const [continuation, setContinuation] = useState('');
  const [reload, setReload] = useState(0);
  const key = useRef<string | undefined>(undefined);
  const retryCountRef = useRef(0);
  const onTraceEventsRef = useRef(onTraceEvents);
  useEffect(() => { onTraceEventsRef.current = onTraceEvents; }, [onTraceEvents]);

  const path = `/executions/${encodeURIComponent(runId)}`;

  // Primary trace fetch with independent error, stale preservation, and bounded retry backoff (UI-05)
  useEffect(() => {
    const controller = new AbortController();
    let timer: ReturnType<typeof setTimeout>;
    async function refreshTrace() {
      try {
        const { data } = await api.get<TracePage>(`${path}/trace`, { signal: controller.signal });
        if (controller.signal.aborted || !data.execution) return;
        retryCountRef.current = 0;
        setRun(data.execution);
        setAnalytics(data.analytics);
        setEvents(data.events);
        setNextEvent(data.next);
        setTraceError('');
        setLastUpdated(new Date().toLocaleTimeString());
        onTraceEventsRef.current?.(runId, data.events);
        if (isActive(data.execution)) {
          timer = setTimeout(() => void refreshTrace(), 1_500);
        }
      } catch (err) {
        if (controller.signal.aborted) return;
        setTraceError(err instanceof Error ? err.message : 'Could not load execution trace');
        if (retryCountRef.current < 3) {
          const delay = Math.min(8_000, 1_500 * 2 ** retryCountRef.current);
          retryCountRef.current += 1;
          timer = setTimeout(() => void refreshTrace(), delay);
        }
      }
    }
    void refreshTrace();
    return () => {
      controller.abort();
      clearTimeout(timer);
    };
  }, [path, reload, runId]);

  // Secondary effects fetch isolated so a 503 on /effects never blocks core run details (UI-05)
  const runIsActive = run ? isActive(run) : false;
  useEffect(() => {
    const controller = new AbortController();
    let timer: ReturnType<typeof setTimeout>;
    async function refreshEffects() {
      try {
        const { data } = await api.get<EffectSummary[]>('/effects', {
          params: { runId },
          signal: controller.signal,
        });
        if (!controller.signal.aborted) {
          setEffects(Array.isArray(data) ? data : []);
          setEffectsError('');
        }
      } catch (err) {
        if (!controller.signal.aborted) {
          setEffectsError(err instanceof Error ? err.message : 'Could not load side-effect ledger');
        }
      }
      if (!controller.signal.aborted && runIsActive) {
        timer = setTimeout(() => void refreshEffects(), 2_500);
      }
    }
    void refreshEffects();
    return () => {
      controller.abort();
      clearTimeout(timer);
    };
  }, [runId, reload, runIsActive]);

  const manualRetry = () => {
    retryCountRef.current = 0;
    setTraceError('');
    setEffectsError('');
    setReload((v) => v + 1);
  };

  async function change(action: 'cancel' | 'resume') {
    setActing(true);
    setActionError('');
    try {
      if (action === 'resume') {
        key.current ??= globalThis.crypto?.randomUUID?.() ?? String(Date.now());
      }
      const { data } = await api.post<{ runId: string }>(`${path}/${action}`, undefined, {
        headers: action === 'resume' ? { 'Idempotency-Key': key.current } : {},
      });
      if (action === 'resume') {
        setContinuation(data.runId);
        key.current = undefined;
      }
      manualRetry();
    } catch (err) {
      setActionError(err instanceof Error ? err.message : 'Execution action failed');
    } finally {
      setActing(false);
    }
  }

  async function loadMoreEvents() {
    if (!nextEvent) return;
    setLoadingEvents(true);
    setActionError('');
    try {
      const { data } = await api.get<TracePage>(`${path}/trace`, { params: { after: nextEvent } });
      setEvents((current) => {
        const seen = new Set(current.map((e) => e.id));
        const merged = [...current, ...data.events.filter((e) => !e.id || !seen.has(e.id))];
        onTraceEventsRef.current?.(runId, merged);
        return merged;
      });
      setNextEvent(data.next);
    } catch (err) {
      setActionError(err instanceof Error ? err.message : 'Could not load more events');
    } finally {
      setLoadingEvents(false);
    }
  }

  if (!run) {
    return traceError ? (
      <ErrorAlert title="Could not load execution trace" message={traceError} onRetry={manualRetry} />
    ) : (
      <div role="status" className="flex items-center gap-2 text-xs text-muted-foreground py-3">
        <Loader2 size={14} className="animate-spin text-primary" /> Loading execution…
      </div>
    );
  }
  const resumable = ['FAILED', 'INTERRUPTED', 'CANCELED'].includes(run.status);

  return (
    <div className="space-y-4 text-xs">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div className="space-y-1">
          <div className="flex flex-wrap items-center gap-2">
            <h3 className="text-base font-semibold text-foreground">
              {run.definition.workflow.name}<span className="sr-only"> · {run.status}</span>
            </h3>
            <StatusBadge status={run.status} />
            {traceError && (
              <span className="font-mono text-[10px] uppercase tracking-wider px-2 py-0.5 rounded-sm bg-warning-bg border border-warning-border text-warning-text">
                Stale
              </span>
            )}
          </div>
          <div className="font-mono text-[11px] text-muted-foreground break-all">
            {run.id}{lastUpdated ? ` · updated ${lastUpdated}` : ''}
          </div>
          {run.parentId && (
            <Link className="text-primary hover:underline font-medium inline-block" to={`?run=${encodeURIComponent(run.parentId)}`}>
              Parent execution
            </Link>
          )}
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <button
            type="button"
            onClick={manualRetry}
            aria-label="Refresh execution trace"
            className="inline-flex items-center gap-1 rounded-md border border-border bg-card px-2.5 py-1.5 font-medium text-muted-foreground hover:text-foreground hover:bg-secondary transition-colors"
          >
            <RefreshCw size={12} /> Refresh
          </button>
          {isActive(run) && (
            <button
              type="button"
              className="rounded-md border border-danger-border bg-danger-bg px-3 py-1.5 font-medium text-danger-text hover:opacity-90 disabled:opacity-50"
              disabled={acting}
              onClick={() => void change('cancel')}
            >
              Cancel execution
            </button>
          )}
          {resumable && !continuation && (
            <button
              type="button"
              className="rounded-md bg-primary px-3 py-1.5 font-medium text-primary-foreground hover:bg-primary-hover disabled:opacity-50"
              disabled={acting}
              onClick={() => void change('resume')}
            >
              Resume unfinished tasks
            </button>
          )}
          {continuation && (
            <Link className="rounded-md border border-border bg-secondary px-3 py-1.5 font-medium text-primary hover:underline" to={`?run=${encodeURIComponent(continuation)}`}>
              Open continuation
            </Link>
          )}
        </div>
      </div>

      {traceError && (
        <ErrorAlert title="Trace refresh failed — showing last loaded state" message={traceError} onRetry={manualRetry} />
      )}
      {effectsError && (
        <ErrorAlert title="Side-effect ledger unavailable" message={effectsError} onRetry={manualRetry} />
      )}
      {actionError && <ErrorAlert title="Execution action failed" message={actionError} />}

      {resumable && !continuation && (
        <p className="text-muted-foreground rounded-md border border-border bg-muted/40 px-3 py-2">
          Unfinished tasks may repeat provider calls or external actions when resumed.
        </p>
      )}
      {run.error && (
        <p className="whitespace-pre-wrap break-words rounded-md border border-danger-border bg-danger-bg px-3 py-2 text-danger-text">
          {run.error}
        </p>
      )}

      {analytics && (
        <section className="space-y-2.5 rounded-lg border border-border bg-muted/30 p-4">
          <h4 className="font-semibold text-foreground">Usage and latency</h4>
          <div className="flex flex-wrap gap-x-5 gap-y-1 text-muted-foreground tabular-nums">
            {analytics.durationMs !== undefined && (
              <span>Execution time: <strong className="text-foreground">{(analytics.durationMs / 1000).toLocaleString()} s</strong></span>
            )}
            <span>
              {analytics.estimatedUsd === undefined
                ? 'No priced usage recorded'
                : <>Estimated cost: <strong className="text-foreground">USD {analytics.estimatedUsd.toFixed(6)}</strong></>}
              {analytics.unpricedCalls > 0 && ` · ${analytics.unpricedCalls} unpriced calls`}
            </span>
          </div>
          {analytics.models.length > 0 && (() => {
            const maxLatency = Math.max(1, ...analytics.models.map((m) => m.p95Ms ?? m.p50Ms ?? 0));
            return (
              <ul className="space-y-2 pt-2 border-t border-border">
                {analytics.models.map((model) => {
                  const barPct = model.p95Ms !== undefined
                    ? Math.max(4, Math.round((model.p95Ms / maxLatency) * 100))
                    : model.p50Ms !== undefined
                      ? Math.max(4, Math.round((model.p50Ms / maxLatency) * 100))
                      : 0;
                  return (
                    <li key={`${model.provider}/${model.model}`} className="font-mono text-[11px] text-muted-foreground tabular-nums space-y-1">
                      <div className="flex flex-wrap items-center justify-between gap-2">
                        <span className="text-foreground font-semibold">{model.provider ? `${model.provider}/` : ''}{model.model}</span>
                        <span>
                          {model.calls} calls · {model.inputTokens} in / {model.outputTokens} out
                          {model.p50Ms !== undefined && ` · p50 ${Math.round(model.p50Ms)} ms`}
                          {model.p95Ms !== undefined && ` · p95 ${Math.round(model.p95Ms)} ms`}
                        </span>
                      </div>
                      {barPct > 0 && (
                        <div className="h-1.5 w-full rounded-sm bg-secondary overflow-hidden">
                          <div className="h-full bg-gradient-to-r from-primary to-gold" style={{ width: `${barPct}%` }} />
                        </div>
                      )}
                    </li>
                  );
                })}
              </ul>
            );
          })()}
        </section>
      )}

      <ul className="divide-y divide-border rounded-lg border border-border bg-card">
        {run.tasks.map((task) => (
          <li key={task.id} className="p-3.5 space-y-1.5">
            <div className="flex flex-wrap items-center gap-2">
              <span className="font-semibold text-foreground">{task.name}</span>
              <StatusBadge status={task.status} />
              {task.skipReason && (
                <span className="text-muted-foreground">({task.skipReason.toLowerCase()})</span>
              )}
              {run.approvals.filter((approval) => approval.taskId === task.id).map((approval) => (
                <span key={approval.id} className="text-muted-foreground">
                  Approval {approval.status.toLowerCase()}
                  {approval.decidedBy && ` · by ${approval.decidedBy}`}
                  {approval.decidedAt && ` · ${new Date(approval.decidedAt).toLocaleString()}`}
                  {approval.reason && ` · "${approval.reason}"`}
                </span>
              ))}
            </div>
            {effects.filter((effect) => effect.taskId === task.id).map((effect) => (
              <div key={effect.idempotencyKey} className="text-muted-foreground font-mono text-[11px]">
                Action [{effect.category}] {effect.operation}{effect.destination ? ` → ${effect.destination}` : ''}: {effect.status}
                {` · attempts ${effect.attempts}`}
                {effect.externalRef && ` · ref ${effect.externalRef}`}
                {effect.resolution && ` · ${effect.resolution}`}
                {effect.resolvedBy && ` by ${effect.resolvedBy}`}
                {effect.resolutionReason && ` ("${effect.resolutionReason}")`}
              </div>
            ))}
            {run.attempts.filter((attempt) => attempt.id === task.id).map((attempt) => (
              <div key={attempt.attempt} className="text-muted-foreground">
                {attempt.iteration === undefined
                  ? `Attempt ${attempt.attempt}`
                  : `Item ${attempt.iteration + 1}, attempt ${attempt.itemAttempt}`}: {attempt.status}{attempt.error ? ` · ${attempt.error}` : ''}
              </div>
            ))}
            {/* Artifact disclosure with sibling Download button (fixes nested-interactive a11y rule, UI-14) */}
            {run.artifacts.filter((artifact) => artifact.taskId === task.id).map((artifact) => (
              <ArtifactRow key={artifact.id} artifact={artifact} />
            ))}
          </li>
        ))}
      </ul>

      {events.length > 0 && (
        <details className="rounded-lg border border-border bg-muted/20 p-3">
          <summary className="cursor-pointer font-semibold text-foreground">
            Execution events ({events.length})
          </summary>
          <ol className="space-y-1 pt-2.5 font-mono text-[11px] text-muted-foreground tabular-nums">
            {events.map((event) => (
              <li key={event.id}>
                {new Date(event.timestamp).toLocaleTimeString()} · <span className="text-foreground">{event.type}</span>
                {event.taskId && ` · ${event.taskId}`}
              </li>
            ))}
          </ol>
          {nextEvent && !isActive(run) && (
            <button
              type="button"
              className="mt-2.5 text-primary font-medium hover:underline"
              disabled={loadingEvents}
              onClick={() => void loadMoreEvents()}
            >
              {loadingEvents ? 'Loading…' : 'Load more events'}
            </button>
          )}
        </details>
      )}
    </div>
  );
}

function ArtifactRow({ artifact }: { artifact: Artifact }) {
  const [open, setOpen] = useState(false);
  return (
    <div className="pt-1 space-y-1.5">
      <div className="flex flex-wrap items-center gap-2">
        <button
          type="button"
          aria-expanded={open}
          onClick={() => setOpen((v) => !v)}
          className="cursor-pointer text-primary font-medium hover:underline text-left"
        >
          {open ? '▾' : '▸'} {artifact.name}
        </button>
        <button
          type="button"
          onClick={() => downloadArtifact(artifact)}
          className="inline-flex items-center gap-1 rounded-md border border-border bg-card px-2 py-0.5 text-[11px] text-foreground hover:bg-secondary"
          aria-label={`Download ${artifact.name}`}
        >
          <Download size={11} /> Download
        </button>
      </div>
      {open && (
        <pre className="overflow-auto rounded-md border border-console-border bg-console-bg text-console-fg p-3 font-mono text-[11px]">
          {JSON.stringify(artifact.data, null, 2)}
        </pre>
      )}
    </div>
  );
}
