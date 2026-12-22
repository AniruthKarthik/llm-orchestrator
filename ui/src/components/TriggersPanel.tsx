import { useState, useEffect, useCallback, type FormEvent } from 'react';
import { Webhook, Trash2, History, RefreshCw, FlaskConical, CheckCircle2, XCircle } from 'lucide-react';
import api from '@/api/client';

interface EventTrigger {
  id: string;
  name: string;
  source: string;
  eventType?: string;
  workflowId: string;
  secretRef: string;
  enabled: boolean;
  cursor?: string;
  subscriptionId?: string;
  subscriptionExpiresAt?: string;
  maxSkewSeconds: number;
}

interface TriggerDelivery {
  id: string;
  deliveryId: string;
  eventType?: string;
  runId?: string;
  status: string;
  error?: string;
  receivedAt: string;
}

interface TriggerTestResult {
  ok: boolean;
  dryRun: boolean;
  triggerId: string;
  workflowId: string;
  checks: Array<{ name: string; ok: boolean; detail: string }>;
}

interface WorkflowOption {
  id: string;
  name: string;
}

const field = 'rounded-md border border-border bg-background px-3 py-2 text-sm';

export function TriggersPanel({ canManage }: { canManage: boolean }) {
  const [items, setItems] = useState<EventTrigger[]>([]);
  const [workflows, setWorkflows] = useState<WorkflowOption[]>([]);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [notice, setNotice] = useState('');
  const [openHistory, setOpenHistory] = useState('');
  const [statusFilter, setStatusFilter] = useState('');
  const [deliveries, setDeliveries] = useState<TriggerDelivery[]>([]);
  const [testEventTypes, setTestEventTypes] = useState<Record<string, string>>({});
  const [testResults, setTestResults] = useState<Record<string, TriggerTestResult>>({});

  const load = useCallback(async () => {
    try {
      const [trigRes, wfRes] = await Promise.all([
        api.get<EventTrigger[]>('/triggers'),
        api.get<{ items: WorkflowOption[] }>('/workflows', { params: { limit: 100 } }).catch(() => ({ data: { items: [] } })),
      ]);
      setItems(Array.isArray(trigRes.data) ? trigRes.data : []);
      setWorkflows(Array.isArray(wfRes.data?.items) ? wfRes.data.items : []);
    } catch (e: unknown) {
      setError(e instanceof Error ? e.message : 'Failed to load triggers');
    }
  }, []);

  useEffect(() => {
    queueMicrotask(() => void load());
  }, [load]);

  const loadDeliveries = async (id: string, filter = statusFilter) => {
    try {
      const qs = filter ? `?status=${encodeURIComponent(filter)}` : '';
      const { data } = await api.get<TriggerDelivery[]>(`/triggers/${encodeURIComponent(id)}/deliveries${qs}`);
      setDeliveries(data);
      setOpenHistory(id);
    } catch (e: unknown) {
      setError(e instanceof Error ? e.message : 'Failed to load trigger deliveries');
    }
  };

  const testTrigger = async (t: EventTrigger) => {
    setBusy(true);
    setError('');
    try {
      const sample = (testEventTypes[t.id] ?? '').trim();
      const { data } = await api.post<TriggerTestResult>(`/triggers/${encodeURIComponent(t.id)}/test`, {
        eventType: sample || undefined,
      });
      setTestResults((prev) => ({ ...prev, [t.id]: data }));
    } catch (err: unknown) {
      setError(err instanceof Error ? err.message : 'Failed to test trigger');
    } finally {
      setBusy(false);
    }
  };

  const create = async (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault();
    const form = e.currentTarget;
    const fd = new FormData(form);
    setBusy(true);
    setError('');
    try {
      await api.post('/triggers', {
        id: String(fd.get('id') ?? '').trim(),
        name: String(fd.get('name') ?? '').trim(),
        source: String(fd.get('source') ?? 'webhook'),
        eventType: String(fd.get('eventType') ?? '').trim(),
        workflowId: String(fd.get('workflowId') ?? '').trim(),
        secretRef: String(fd.get('secretRef') ?? '').trim(),
        enabled: true,
        maxSkewSeconds: Number(fd.get('maxSkewSeconds') ?? 300),
      });
      form.reset();
      await load();
    } catch (err: unknown) {
      setError(err instanceof Error ? err.message : 'Failed to create trigger');
    } finally {
      setBusy(false);
    }
  };

  const renew = async (t: EventTrigger) => {
    setBusy(true);
    setError('');
    try {
      const exp = new Date(Date.now() + 7 * 24 * 3600 * 1000).toISOString();
      await api.post(`/triggers/${encodeURIComponent(t.id)}/renew`, { subscriptionExpiresAt: exp });
      await load();
    } catch (err: unknown) {
      setError(err instanceof Error ? err.message : 'Failed to renew subscription');
    } finally {
      setBusy(false);
    }
  };

  const reEnroll = async (t: EventTrigger) => {
    setBusy(true);
    setError('');
    setNotice('');
    try {
      await api.put(`/triggers/${encodeURIComponent(t.id)}`, {
        id: t.id,
        name: t.name,
        source: t.source,
        eventType: t.eventType ?? '',
        workflowId: t.workflowId,
        secretRef: t.secretRef,
        enabled: t.enabled,
        maxSkewSeconds: t.maxSkewSeconds || 300,
      });
      setNotice(`Trigger "${t.id}" re-saved and enrolled with your operator identity.`);
      await load();
    } catch (err: unknown) {
      setError(err instanceof Error ? err.message : 'Failed to enroll trigger');
    } finally {
      setBusy(false);
    }
  };

  const remove = async (id: string) => {
    setBusy(true);
    setError('');
    setNotice('');
    try {
      await api.delete(`/triggers/${encodeURIComponent(id)}`);
      await load();
    } catch (err: unknown) {
      setError(err instanceof Error ? err.message : 'Failed to delete trigger');
    } finally {
      setBusy(false);
    }
  };

  return (
    <section className="editorial-card-static p-4 sm:p-6 space-y-4">
      <div className="flex items-center gap-2">
        <Webhook size={18} />
        <h2 className="text-base font-semibold">Event Triggers &amp; Subscriptions</h2>
      </div>
      {!canManage && (
        <p role="note" className="rounded border border-border bg-muted/40 px-3 py-2 text-xs text-muted-foreground">
          Read-only view: creating, testing, renewing, or deleting triggers requires the operator or owner role.
        </p>
      )}
      {error && <p className="text-sm text-destructive" role="alert">{error}</p>}
      {notice && <p className="text-xs text-success-text" role="status">{notice}</p>}

      {items.length === 0 ? (
        <p className="text-sm text-muted-foreground">No inbound event triggers configured.</p>
      ) : (
        <div className="space-y-3">
          {items.map((t) => {
            const testResult = testResults[t.id];
            return (
              <div key={t.id} className="rounded-md border border-border p-3 space-y-2 text-sm">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div>
                    <span className="font-medium">{t.name || t.id}</span>{' '}
                    <span className="text-xs uppercase px-2 py-0.5 rounded bg-secondary text-secondary-foreground">{t.source}</span>{' '}
                    <span className="text-muted-foreground">→ {t.workflowId}</span>
                  </div>
                  <div className="flex flex-wrap items-center gap-2">
                    <button type="button" onClick={() => openHistory === t.id ? setOpenHistory('') : void loadDeliveries(t.id)} className="inline-flex items-center gap-1 rounded border border-border px-2 py-1 text-xs hover:bg-secondary">
                      <History size={12} /> Deliveries
                    </button>
                    {canManage && (
                      <>
                        <input
                          type="text"
                          aria-label={`Sample event type for ${t.id}`}
                          placeholder="Sample event type"
                          value={testEventTypes[t.id] ?? ''}
                          onChange={(e) => setTestEventTypes((prev) => ({ ...prev, [t.id]: e.target.value }))}
                          className="h-7 w-36 rounded border border-border bg-background px-2 text-xs"
                        />
                        <button type="button" disabled={busy} onClick={() => void testTrigger(t)} aria-label={`Test trigger ${t.id}`} className="inline-flex items-center gap-1 rounded border border-primary/40 bg-primary/10 px-2 py-1 text-xs font-medium text-primary hover:bg-primary/20">
                          <FlaskConical size={12} /> Test trigger
                        </button>
                        <button type="button" disabled={busy} onClick={() => void reEnroll(t)} title="Re-save trigger to enroll current operator identity" className="inline-flex items-center gap-1 rounded border border-border px-2 py-1 text-xs hover:bg-secondary">
                          <RefreshCw size={12} /> Enroll
                        </button>
                        <button type="button" disabled={busy} onClick={() => void renew(t)} className="inline-flex items-center gap-1 rounded border border-border px-2 py-1 text-xs hover:bg-secondary">
                          <RefreshCw size={12} /> Renew
                        </button>
                        <button type="button" disabled={busy} onClick={() => void remove(t.id)} aria-label={`Delete trigger ${t.id}`} className="inline-flex items-center gap-1 rounded border border-border px-2 py-1 text-xs text-danger-text hover:bg-danger-bg hover:border-danger-border">
                          <Trash2 size={12} />
                        </button>
                      </>
                    )}
                  </div>
                </div>
                <div className="text-xs text-muted-foreground flex flex-wrap gap-x-4 gap-y-1">
                  <span>Ingress: /api/v1/triggers/{t.id}/events</span>
                  <span>Filter: {t.eventType || '*'}</span>
                  <span>Secret ref: {t.secretRef}</span>
                  {t.cursor && <span>Cursor: {t.cursor}</span>}
                  {t.subscriptionExpiresAt && <span>Sub expires: {new Date(t.subscriptionExpiresAt).toLocaleString()}</span>}
                </div>
                {testResult && (
                  <div role="status" className={`rounded border p-2.5 text-xs space-y-1.5 ${testResult.ok ? 'border-success-border bg-success-bg' : 'border-warning-border bg-warning-bg'}`}>
                    <div className="font-semibold flex items-center gap-1.5">
                      {testResult.ok ? <CheckCircle2 size={13} className="text-success-text" /> : <XCircle size={13} className="text-warning-text" />}
                      {testResult.ok ? 'Trigger dry-run passed' : 'Trigger dry-run found issues'}
                    </div>
                    <ul className="space-y-1">
                      {testResult.checks.map((chk) => (
                        <li key={chk.name} className="flex items-start gap-1.5">
                          {chk.ok ? <CheckCircle2 size={12} className="text-success-text mt-0.5 shrink-0" /> : <XCircle size={12} className="text-danger-text mt-0.5 shrink-0" />}
                          <span><span className="font-medium capitalize">{chk.name.replace(/_/g, ' ')}:</span> {chk.detail}</span>
                        </li>
                      ))}
                    </ul>
                  </div>
                )}
                {openHistory === t.id && (
                  <div className="border-t border-border pt-2 space-y-2 text-xs">
                    <div className="flex items-center gap-2">
                      <label htmlFor={`trigger-status-filter-${t.id}`}>Status filter:</label>
                      <select id={`trigger-status-filter-${t.id}`} value={statusFilter} onChange={(e) => { setStatusFilter(e.target.value); void loadDeliveries(t.id, e.target.value); }} className="rounded border border-border bg-background px-2 py-1 text-xs">
                        <option value="">All</option>
                        <option value="DISPATCHED">Dispatched</option>
                        <option value="FAILED">Failed</option>
                        <option value="REJECTED">Rejected</option>
                      </select>
                    </div>
                    {deliveries.length === 0 ? (
                      <p className="text-muted-foreground">No matching deliveries.</p>
                    ) : deliveries.map((d) => (
                      <div key={d.id} className="flex flex-wrap justify-between gap-2">
                        <span>{new Date(d.receivedAt).toLocaleString()} · <strong>{d.status}</strong> · {d.deliveryId} {d.runId && `(${d.runId})`}</span>
                        {d.error && <span className="text-destructive">{d.error}</span>}
                      </div>
                    ))}
                  </div>
                )}
              </div>
            );
          })}
        </div>
      )}

      {canManage && (
        <form onSubmit={create} className="grid grid-cols-1 md:grid-cols-2 gap-3 pt-3 border-t border-border">
          <input name="id" required placeholder="Trigger ID (e.g. drive-changes)" aria-label="Trigger ID" className={field} />
          <input name="name" placeholder="Display name" aria-label="Trigger name" className={field} />
          <select name="source" defaultValue="webhook" aria-label="Trigger source" className={field}>
            <option value="webhook">Generic webhook</option>
            <option value="api">External API</option>
            <option value="gmail">Gmail</option>
            <option value="imap">IMAP mail</option>
            <option value="slack">Slack</option>
            <option value="discord">Discord</option>
            <option value="whatsapp">WhatsApp Business</option>
            <option value="drive">Google Drive changes</option>
            <option value="calendar">Google Calendar changes</option>
          </select>
          {workflows.length > 0 ? (
            <select name="workflowId" required defaultValue="" aria-label="Trigger workflow" className={field}>
              <option value="" disabled>Select target workflow…</option>
              {workflows.map((wf) => (
                <option key={wf.id} value={wf.id}>{wf.name} ({wf.id})</option>
              ))}
            </select>
          ) : (
            <input name="workflowId" required placeholder="Workflow ID" aria-label="Trigger workflow" className={field} />
          )}
          <input name="secretRef" required placeholder="Vault secret credential ID" aria-label="Trigger secret ref" className={field} />
          <input name="eventType" placeholder="Event type filter (optional, * = all)" aria-label="Trigger event filter" className={field} />
          <input name="maxSkewSeconds" type="number" min={10} max={3600} defaultValue={300} aria-label="Max clock skew seconds" className={field} />
          <div className="md:col-span-2">
            <button type="submit" disabled={busy} className="rounded-md bg-primary px-4 py-2 text-sm font-medium text-primary-foreground hover:opacity-90">
              Create trigger
            </button>
          </div>
        </form>
      )}
    </section>
  );
}
