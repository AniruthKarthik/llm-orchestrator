import { useEffect, useRef, useState } from 'react';
import { Link, useSearchParams } from 'react-router-dom';
import { Download } from 'lucide-react';
import api from '@/api/client';
import { downloadArtifact } from '@/lib/downloadArtifact';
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

export function ExecutionHistory() {
  const [params] = useSearchParams();
  const runId = params.get('run');
  const workflowId = params.get('workflow');
  const [list, setList] = useState<Run[]>([]);
  const [error, setError] = useState('');
  const [loading, setLoading] = useState(true);
  const [before, setBefore] = useState('');

  useEffect(() => {
    if (runId) return;
    const controller = new AbortController();
    let next: ReturnType<typeof setTimeout>;
    async function refresh() {
      try {
        const { data } = await api.get<Run[]>('/executions', {
          params: { workflowId, before, limit: 30 }, signal: controller.signal,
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
  }, [workflowId, before, runId]);

  return (
    <section className="rounded-lg border border-border bg-card p-4 space-y-4">
      <div className="flex items-center justify-between gap-3">
        <h2 className="text-sm font-semibold">Execution history</h2>
        {(runId || workflowId) && <Link to="/executions" className="text-xs text-primary">All executions</Link>}
      </div>
      {error && <p role="alert" className="text-xs text-red-600">{error}</p>}
      {runId ? (
        <RunDetails key={runId} runId={runId} />
      ) : (
        <>
          {loading && <p className="text-xs text-muted-foreground">Loading executions…</p>}
          {!loading && !error && list.length === 0 && <p className="text-xs text-muted-foreground">No executions found.</p>}
          <ul className="divide-y divide-border">
            {list.map((run) => (
              <li key={run.id}>
                <Link to={`?run=${encodeURIComponent(run.id)}`} className="flex flex-wrap items-center gap-x-4 gap-y-1 py-2 text-xs hover:text-primary">
                  <span className="font-medium">{run.workflowId}</span>
                  <span>{run.status}</span>
                  <span className="text-muted-foreground">{new Date(run.createdAt).toLocaleString()}</span>
                  <span className="font-mono text-muted-foreground break-all">{run.id}</span>
                </Link>
              </li>
            ))}
          </ul>
          <div className="flex gap-3 text-xs">
            {before && <button onClick={() => setBefore('')} className="text-primary">Newest</button>}
            {list.length === 30 && <button onClick={() => setBefore(list[29].id)} className="text-primary">Older executions</button>}
          </div>
        </>
      )}
    </section>
  );
}

function RunDetails({ runId }: { runId: string }) {
  const [run, setRun] = useState<RunDetail>();
  const [effects, setEffects] = useState<EffectSummary[]>([]);
  const [events, setEvents] = useState<WsEvent[]>([]);
  const [analytics, setAnalytics] = useState<RunAnalytics>();
  const [nextEvent, setNextEvent] = useState<string>();
  const [loadingEvents, setLoadingEvents] = useState(false);
  const [error, setError] = useState('');
  const [acting, setActing] = useState(false);
  const [continuation, setContinuation] = useState('');
  const [reload, setReload] = useState(0);
  const key = useRef<string | undefined>(undefined);
  const path = `/executions/${encodeURIComponent(runId)}`;

  useEffect(() => {
    const controller = new AbortController();
    let next: ReturnType<typeof setTimeout>;
    async function refresh() {
      try {
        const [{ data }, effectsRes] = await Promise.all([
          api.get<TracePage>(`${path}/trace`, { signal: controller.signal }),
          api.get<EffectSummary[]>('/effects', { params: { runId }, signal: controller.signal }),
        ]);
        if (controller.signal.aborted || !data.execution) return;
        setRun(data.execution);
        setEffects(effectsRes.data);
        setAnalytics(data.analytics);
        setEvents(data.events);
        setNextEvent(data.next);
        if (isActive(data.execution)) next = setTimeout(refresh, 1_500);
      } catch (err) {
        if (!controller.signal.aborted) setError(err instanceof Error ? err.message : 'Could not load execution');
      }
    }
    void refresh();
    return () => {
      controller.abort();
      clearTimeout(next);
    };
  }, [path, reload, runId]);

  async function change(action: 'cancel' | 'resume') {
    setActing(true);
    setError('');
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
      setReload((version) => version + 1);
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Execution action failed');
    } finally {
      setActing(false);
    }
  }

  async function loadMoreEvents() {
    if (!nextEvent) return;
    setLoadingEvents(true);
    try {
      const { data } = await api.get<TracePage>(`${path}/trace`, { params: { after: nextEvent } });
      setEvents((current) => [...current, ...data.events]);
      setNextEvent(data.next);
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Could not load more events');
    } finally {
      setLoadingEvents(false);
    }
  }

  if (!run) return <p role={error ? 'alert' : 'status'} className="text-xs">{error || 'Loading execution…'}</p>;
  const resumable = ['FAILED', 'INTERRUPTED', 'CANCELED'].includes(run.status);
  return (
    <div className="space-y-4 text-xs">
      <div className="flex flex-wrap justify-between gap-3">
        <div>
          <h3 className="text-sm font-semibold">{run.definition.workflow.name} · {run.status}</h3>
          <div className="font-mono text-muted-foreground break-all">{run.id}</div>
          {run.parentId && <Link className="text-primary" to={`?run=${encodeURIComponent(run.parentId)}`}>Parent execution</Link>}
        </div>
        {isActive(run) && <button className="rounded border px-3 py-1.5" disabled={acting} onClick={() => change('cancel')}>Cancel execution</button>}
        {resumable && !continuation && <button className="rounded border px-3 py-1.5" disabled={acting} onClick={() => change('resume')}>Resume unfinished tasks</button>}
        {continuation && <Link className="text-primary" to={`?run=${encodeURIComponent(continuation)}`}>Open continuation</Link>}
      </div>
      {resumable && !continuation && <p className="text-muted-foreground">Unfinished tasks may repeat provider calls or external actions.</p>}
      {error && <p role="alert" className="text-red-600">{error}</p>}
      {run.error && <p className="whitespace-pre-wrap break-words text-muted-foreground">{run.error}</p>}
      {analytics && (
        <section className="space-y-2 rounded border border-border p-3">
          <h4 className="font-semibold">Usage and latency</h4>
          {analytics.durationMs !== undefined && <p>Execution time: {(analytics.durationMs / 1000).toLocaleString()} s</p>}
          <p>
            {analytics.estimatedUsd === undefined
              ? 'No priced usage recorded'
              : `Estimated cost: USD ${analytics.estimatedUsd.toFixed(6)}`}
            {analytics.unpricedCalls > 0 && ` · ${analytics.unpricedCalls} unpriced calls`}
          </p>
          <ul className="space-y-1">
            {analytics.models.map((model) => (
              <li key={`${model.provider}/${model.model}`}>
                {model.provider ? `${model.provider}/` : ''}{model.model} · {model.calls} calls · {model.inputTokens} input / {model.outputTokens} output tokens
                {model.p50Ms !== undefined && ` · p50 ${Math.round(model.p50Ms)} ms`}
                {model.p95Ms !== undefined && ` · p95 ${Math.round(model.p95Ms)} ms`}
              </li>
            ))}
          </ul>
        </section>
      )}
      <ul className="divide-y divide-border">
        {run.tasks.map((task) => (
          <li key={task.id} className="py-2">
            <span className="font-medium">{task.name}</span> · {task.status}{task.skipReason && ` (${task.skipReason.toLowerCase()})`}
            {run.approvals.filter((approval) => approval.taskId === task.id).map((approval) => (
              <span key={approval.id} className="ml-2 text-muted-foreground">
                Approval {approval.status.toLowerCase()}
                {approval.decidedBy && ` · by ${approval.decidedBy}`}
                {approval.decidedAt && ` · ${new Date(approval.decidedAt).toLocaleString()}`}
                {approval.reason && ` · "${approval.reason}"`}
              </span>
            ))}
            {effects.filter((effect) => effect.taskId === task.id).map((effect) => (
              <div key={effect.idempotencyKey} className="mt-1 text-muted-foreground">
                Action [{effect.category}] {effect.operation}{effect.destination ? ` → ${effect.destination}` : ''}: {effect.status}
                {` · attempts ${effect.attempts}`}
                {effect.externalRef && ` · ref ${effect.externalRef}`}
                {effect.resolution && ` · ${effect.resolution}`}
                {effect.resolvedBy && ` by ${effect.resolvedBy}`}
                {effect.resolutionReason && ` ("${effect.resolutionReason}")`}
              </div>
            ))}
            {run.attempts.filter((attempt) => attempt.id === task.id).map((attempt) => (
              <div key={attempt.attempt} className="mt-1 text-muted-foreground">
                {attempt.iteration === undefined
                  ? `Attempt ${attempt.attempt}`
                  : `Item ${attempt.iteration + 1}, attempt ${attempt.itemAttempt}`}: {attempt.status}{attempt.error ? ` · ${attempt.error}` : ''}
              </div>
            ))}
            {run.artifacts.filter((artifact) => artifact.taskId === task.id).map((artifact) => (
              <details key={artifact.id} className="mt-1">
                <summary className="cursor-pointer text-primary inline-flex items-center gap-2">
                  <span>{artifact.name}</span>
                  <button
                    type="button"
                    onClick={(e) => { e.preventDefault(); downloadArtifact(artifact); }}
                    className="inline-flex items-center gap-1 rounded border border-border px-2 py-0.5 text-[11px] text-foreground hover:bg-secondary"
                    aria-label={`Download ${artifact.name}`}
                  >
                    <Download size={11} /> Download
                  </button>
                </summary>
                <pre className="overflow-auto rounded bg-muted p-2">{JSON.stringify(artifact.data, null, 2)}</pre>
              </details>
            ))}
          </li>
        ))}
      </ul>
      {events.length > 0 && (
        <details>
          <summary className="cursor-pointer font-medium">Execution events</summary>
          <ol className="space-y-1 pt-2">
            {events.map((event) => <li key={event.id}>{new Date(event.timestamp).toLocaleTimeString()} · {event.type}{event.taskId && ` · ${event.taskId}`}</li>)}
          </ol>
          {nextEvent && !isActive(run) && (
            <button className="mt-2 text-primary" disabled={loadingEvents} onClick={loadMoreEvents}>Load more events</button>
          )}
        </details>
      )}
    </div>
  );
}
