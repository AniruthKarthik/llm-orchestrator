import { useState, useEffect, useCallback, type FormEvent } from 'react';
import { Webhook, Trash2, History, RefreshCw } from 'lucide-react';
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

const field = 'rounded-md border border-border bg-background px-3 py-2 text-sm';

export function TriggersPanel({ canManage }: { canManage: boolean }) {
  const [items, setItems] = useState<EventTrigger[]>([]);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [openHistory, setOpenHistory] = useState('');
  const [statusFilter, setStatusFilter] = useState('');
  const [deliveries, setDeliveries] = useState<TriggerDelivery[]>([]);

  const load = useCallback(async () => {
    try {
      const { data } = await api.get<EventTrigger[]>('/triggers');
      setItems(data);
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

  const remove = async (id: string) => {
    setBusy(true);
    setError('');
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
    <section className="rounded-lg border border-border bg-card p-5 space-y-4">
      <div className="flex items-center gap-2">
        <Webhook size={18} />
        <h2 className="text-base font-semibold">Event Triggers & Subscriptions</h2>
      </div>
      {error && <p className="text-sm text-destructive" role="alert">{error}</p>}

      {items.length === 0 ? (
        <p className="text-sm text-muted-foreground">No inbound event triggers configured.</p>
      ) : (
        <div className="space-y-3">
          {items.map((t) => (
            <div key={t.id} className="rounded-md border border-border p-3 space-y-2 text-sm">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div>
                  <span className="font-medium">{t.name || t.id}</span>{' '}
                  <span className="text-xs uppercase px-2 py-0.5 rounded bg-secondary text-secondary-foreground">{t.source}</span>{' '}
                  <span className="text-muted-foreground">→ {t.workflowId}</span>
                </div>
                <div className="flex items-center gap-2">
                  <button type="button" onClick={() => openHistory === t.id ? setOpenHistory('') : void loadDeliveries(t.id)} className="inline-flex items-center gap-1 rounded border border-border px-2 py-1 text-xs">
                    <History size={12} /> Deliveries
                  </button>
                  {canManage && (
                    <>
                      <button type="button" disabled={busy} onClick={() => void renew(t)} className="inline-flex items-center gap-1 rounded border border-border px-2 py-1 text-xs">
                        <RefreshCw size={12} /> Renew
                      </button>
                      <button type="button" disabled={busy} onClick={() => void remove(t.id)} className="inline-flex items-center gap-1 rounded border border-border px-2 py-1 text-xs text-destructive">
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
              {openHistory === t.id && (
                <div className="border-t border-border pt-2 space-y-2 text-xs">
                  <div className="flex items-center gap-2">
                    <label>Status filter:</label>
                    <select value={statusFilter} onChange={(e) => { setStatusFilter(e.target.value); void loadDeliveries(t.id, e.target.value); }} className="rounded border border-border bg-background px-2 py-1 text-xs">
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
          ))}
        </div>
      )}

      {canManage && (
        <form onSubmit={create} className="grid grid-cols-1 md:grid-cols-2 gap-3 pt-3 border-t border-border">
          <input name="id" required placeholder="Trigger ID (e.g. drive-changes)" className={field} />
          <input name="name" placeholder="Display name" className={field} />
          <select name="source" defaultValue="webhook" className={field}>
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
          <input name="workflowId" required placeholder="Workflow ID" className={field} />
          <input name="secretRef" required placeholder="Vault secret credential ID" className={field} />
          <input name="eventType" placeholder="Event type filter (optional, * = all)" className={field} />
          <input name="maxSkewSeconds" type="number" min={10} max={3600} defaultValue={300} className={field} />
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

