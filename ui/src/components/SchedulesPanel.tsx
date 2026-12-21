import { useState, useEffect, useCallback, type FormEvent } from 'react';
import { CalendarClock, Pause, Play, Trash2, History } from 'lucide-react';
import api from '@/api/client';

interface Schedule {
  id: string;
  workflowId: string;
  name: string;
  kind: 'cron' | 'interval';
  cronExpr?: string;
  intervalSeconds?: number;
  timezone: string;
  enabled: boolean;
  missedPolicy: string;
  overlapPolicy: string;
  pollCursor?: string;
  nextRunAt?: string;
  lastRunAt?: string;
  lastStatus?: string;
  lastError?: string;
}

interface Delivery {
  id: string;
  scheduledFor: string;
  runId?: string;
  status: string;
  error?: string;
  cursorBefore?: string;
  cursorAfter?: string;
}

const field = 'rounded-md border border-border bg-background px-3 py-2 text-sm';

export function SchedulesPanel({ canManage }: { canManage: boolean }) {
  const [items, setItems] = useState<Schedule[]>([]);
  const [kind, setKind] = useState<'cron' | 'interval'>('cron');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [openHistory, setOpenHistory] = useState<string>('');
  const [deliveries, setDeliveries] = useState<Delivery[]>([]);

  const load = useCallback(async () => {
    try {
      const { data } = await api.get<Schedule[]>('/schedules');
      setItems(data);
    } catch (e: unknown) {
      setError(e instanceof Error ? e.message : 'Failed to load schedules');
    }
  }, []);

  useEffect(() => {
    queueMicrotask(() => void load());
  }, [load]);

  const loadHistory = async (id: string) => {
    if (openHistory === id) {
      setOpenHistory('');
      return;
    }
    try {
      const { data } = await api.get<Delivery[]>(`/schedules/${encodeURIComponent(id)}/deliveries`);
      setDeliveries(data);
      setOpenHistory(id);
    } catch (e: unknown) {
      setError(e instanceof Error ? e.message : 'Failed to load delivery history');
    }
  };

  const create = async (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault();
    const form = e.currentTarget;
    const fd = new FormData(form);
    setBusy(true);
    setError('');
    try {
      let input: Record<string, unknown> = {};
      const rawInput = String(fd.get('input') ?? '').trim();
      if (rawInput) input = JSON.parse(rawInput);
      await api.post('/schedules', {
        id: String(fd.get('id') ?? '').trim(),
        name: String(fd.get('name') ?? '').trim(),
        workflowId: String(fd.get('workflowId') ?? '').trim(),
        kind,
        cronExpr: kind === 'cron' ? String(fd.get('cronExpr') ?? '').trim() : '',
        intervalSeconds: kind === 'interval' ? Number(fd.get('intervalSeconds') ?? 60) : 0,
        timezone: String(fd.get('timezone') ?? 'UTC').trim() || 'UTC',
        enabled: true,
        missedPolicy: String(fd.get('missedPolicy') ?? 'skip'),
        overlapPolicy: String(fd.get('overlapPolicy') ?? 'skip'),
        input,
      });
      form.reset();
      await load();
    } catch (err: unknown) {
      setError(err instanceof Error ? err.message : 'Failed to create schedule');
    } finally {
      setBusy(false);
    }
  };

  const act = async (path: string, method: 'post' | 'delete' = 'post') => {
    setBusy(true);
    setError('');
    try {
      if (method === 'delete') await api.delete(path);
      else await api.post(path);
      await load();
    } catch (err: unknown) {
      setError(err instanceof Error ? err.message : 'Schedule action failed');
    } finally {
      setBusy(false);
    }
  };

  return (
    <section className="editorial-card-static p-6 space-y-4">
      <div className="flex items-center gap-2">
        <CalendarClock size={18} />
        <h2 className="text-base font-semibold">Schedules & Poll Jobs</h2>
      </div>
      {error && <p className="text-sm text-destructive" role="alert">{error}</p>}

      {items.length === 0 ? (
        <p className="text-sm text-muted-foreground">No recurring schedules configured.</p>
      ) : (
        <div className="space-y-3">
          {items.map((s) => (
            <div key={s.id} className="rounded-md border border-border p-3 space-y-2 text-sm">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div>
                  <span className="font-medium">{s.name || s.id}</span>{' '}
                  <span className="text-muted-foreground">({s.workflowId})</span>{' '}
                  <span className={`text-xs px-2 py-0.5 rounded-sm border ${s.enabled ? 'bg-success-bg text-success-text border-success-border' : 'bg-warning-bg text-warning-text border-warning-border'}`}>
                    {s.enabled ? 'Active' : 'Paused'}
                  </span>
                </div>
                <div className="flex items-center gap-2">
                  <button type="button" onClick={() => void loadHistory(s.id)} className="inline-flex items-center gap-1 rounded border border-border px-2 py-1 text-xs">
                    <History size={12} /> History
                  </button>
                  {canManage && (
                    <>
                      <button type="button" disabled={busy} onClick={() => void act(`/schedules/${encodeURIComponent(s.id)}/${s.enabled ? 'pause' : 'resume'}`)} className="inline-flex items-center gap-1 rounded border border-border px-2 py-1 text-xs">
                        {s.enabled ? <><Pause size={12} /> Pause</> : <><Play size={12} /> Resume</>}
                      </button>
                      <button type="button" disabled={busy} onClick={() => void act(`/schedules/${encodeURIComponent(s.id)}/trigger`)} className="inline-flex items-center gap-1 rounded border border-border px-2 py-1 text-xs">
                        Run now
                      </button>
                      <button type="button" disabled={busy} onClick={() => void act(`/schedules/${encodeURIComponent(s.id)}`, 'delete')} className="inline-flex items-center gap-1 rounded border border-border px-2 py-1 text-xs text-destructive">
                        <Trash2 size={12} />
                      </button>
                    </>
                  )}
                </div>
              </div>
              <div className="text-xs text-muted-foreground flex flex-wrap gap-x-4 gap-y-1">
                <span>{s.kind === 'cron' ? `Cron: ${s.cronExpr}` : `Every ${s.intervalSeconds}s`}</span>
                <span>TZ: {s.timezone}</span>
                <span>Missed: {s.missedPolicy}</span>
                <span>Overlap: {s.overlapPolicy}</span>
                {s.pollCursor && <span>Cursor: {s.pollCursor}</span>}
                {s.nextRunAt && <span>Next: {new Date(s.nextRunAt).toLocaleString()}</span>}
                {s.lastStatus && <span>Last: {s.lastStatus}</span>}
              </div>
              {s.lastError && <p className="text-xs text-destructive">{s.lastError}</p>}
              {openHistory === s.id && (
                <div className="border-t border-border pt-2 space-y-1 text-xs">
                  {deliveries.length === 0 ? (
                    <p className="text-muted-foreground">No deliveries recorded yet.</p>
                  ) : deliveries.map((d) => (
                    <div key={d.id} className="flex flex-wrap justify-between gap-2">
                      <span>{new Date(d.scheduledFor).toLocaleString()} · <strong>{d.status}</strong> {d.runId && `(${d.runId})`}</span>
                      <span className="text-muted-foreground">
                        {(d.cursorBefore || d.cursorAfter) && `cursor: ${d.cursorBefore || '∅'} → ${d.cursorAfter || '∅'}`}
                        {d.error && ` · ${d.error}`}
                      </span>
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
          <input name="id" required placeholder="Schedule ID (e.g. inbox-poll)" className={field} />
          <input name="name" placeholder="Display name" className={field} />
          <input name="workflowId" required placeholder="Workflow ID" className={field} />
          <select name="kind" value={kind} onChange={(e) => setKind(e.target.value as 'cron' | 'interval')} className={field}>
            <option value="cron">Cron expression</option>
            <option value="interval">Fixed interval</option>
          </select>
          {kind === 'cron' ? (
            <input name="cronExpr" required defaultValue="0 * * * *" placeholder="0 9 * * 1-5" className={field} />
          ) : (
            <input name="intervalSeconds" required type="number" min={1} defaultValue={60} className={field} />
          )}
          <input name="timezone" defaultValue="UTC" placeholder="IANA Timezone (e.g. America/New_York)" className={field} />
          <select name="missedPolicy" defaultValue="skip" className={field}>
            <option value="skip">Missed: Skip backlog</option>
            <option value="catch_up_one">Missed: Catch up latest once</option>
            <option value="catch_up_all">Missed: Catch up all (max 24)</option>
          </select>
          <select name="overlapPolicy" defaultValue="skip" className={field}>
            <option value="skip">Overlap: Skip if running</option>
            <option value="queue">Overlap: Queue behind active run</option>
          </select>
          <input name="input" placeholder='Optional JSON input (e.g. {"mailbox":"INBOX"})' className={`${field} md:col-span-2`} />
          <div className="md:col-span-2">
            <button type="submit" disabled={busy} className="rounded-md bg-primary px-4 py-2 text-sm font-medium text-primary-foreground hover:opacity-90">
              Create schedule
            </button>
          </div>
        </form>
      )}
    </section>
  );
}

