import { useState, useEffect, useCallback, type FormEvent } from 'react';
import { CalendarClock, Pause, Play, Trash2, History, RefreshCw } from 'lucide-react';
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
  input?: Record<string, unknown>;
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

const field = 'w-full rounded-md border border-input bg-background px-3 py-2 text-sm text-foreground focus:outline-none focus:border-primary focus:ring-2 focus:ring-primary/20';

export function SchedulesPanel({ canManage }: { canManage: boolean }) {
  const [items, setItems] = useState<Schedule[]>([]);
  const [kind, setKind] = useState<'cron' | 'interval'>('cron');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [notice, setNotice] = useState('');
  const [openHistory, setOpenHistory] = useState<string>('');
  const [deliveries, setDeliveries] = useState<Delivery[]>([]);

  const load = useCallback(async () => {
    try {
      const { data } = await api.get<Schedule[]>('/schedules');
      setItems(Array.isArray(data) ? data : []);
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
      setDeliveries(Array.isArray(data) ? data : []);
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
    setNotice('');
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

  const reEnroll = async (s: Schedule) => {
    setBusy(true);
    setError('');
    setNotice('');
    try {
      await api.put(`/schedules/${encodeURIComponent(s.id)}`, {
        id: s.id,
        name: s.name,
        workflowId: s.workflowId,
        kind: s.kind,
        cronExpr: s.cronExpr,
        intervalSeconds: s.intervalSeconds,
        timezone: s.timezone,
        enabled: s.enabled,
        missedPolicy: s.missedPolicy,
        overlapPolicy: s.overlapPolicy,
        input: s.input ?? {},
      });
      setNotice(`Schedule "${s.id}" re-saved and enrolled with your operator identity.`);
      await load();
    } catch (err: unknown) {
      setError(err instanceof Error ? err.message : 'Failed to enroll schedule');
    } finally {
      setBusy(false);
    }
  };

  const act = async (path: string, method: 'post' | 'delete' = 'post') => {
    setBusy(true);
    setError('');
    setNotice('');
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
    <section className="editorial-card-static p-4 sm:p-6 space-y-4">
      <div className="flex items-center gap-2">
        <CalendarClock size={18} />
        <h2 className="text-base font-semibold">Schedules &amp; Poll Jobs</h2>
      </div>
      {error && <p className="text-sm text-destructive" role="alert">{error}</p>}
      {notice && <p className="text-xs text-success-text" role="status">{notice}</p>}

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
                <div className="flex flex-wrap items-center gap-2">
                  <button type="button" onClick={() => void loadHistory(s.id)} className="inline-flex items-center gap-1 rounded border border-border px-2 py-1 text-xs hover:bg-secondary">
                    <History size={12} /> History
                  </button>
                  {canManage && (
                    <>
                      <button type="button" disabled={busy} onClick={() => void reEnroll(s)} title="Re-save schedule to enroll current operator identity" className="inline-flex items-center gap-1 rounded border border-border px-2 py-1 text-xs hover:bg-secondary">
                        <RefreshCw size={12} /> Enroll
                      </button>
                      <button type="button" disabled={busy} onClick={() => void act(`/schedules/${encodeURIComponent(s.id)}/${s.enabled ? 'pause' : 'resume'}`)} className="inline-flex items-center gap-1 rounded border border-border px-2 py-1 text-xs hover:bg-secondary">
                        {s.enabled ? <><Pause size={12} /> Pause</> : <><Play size={12} /> Resume</>}
                      </button>
                      <button type="button" disabled={busy} onClick={() => void act(`/schedules/${encodeURIComponent(s.id)}/trigger`)} className="inline-flex items-center gap-1 rounded border border-border px-2 py-1 text-xs hover:bg-secondary">
                        Run now
                      </button>
                      <button type="button" aria-label={`Delete schedule ${s.name || s.id}`} disabled={busy} onClick={() => void act(`/schedules/${encodeURIComponent(s.id)}`, 'delete')} className="inline-flex items-center gap-1 rounded border border-border px-2 py-1 text-xs text-destructive hover:bg-danger-bg">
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
          <label className="block space-y-1 text-xs">
            <span className="font-medium text-foreground">Schedule ID</span>
            <input name="id" required placeholder="e.g. inbox-poll" className={field} />
          </label>
          <label className="block space-y-1 text-xs">
            <span className="font-medium text-foreground">Display name</span>
            <input name="name" placeholder="Optional label" className={field} />
          </label>
          <label className="block space-y-1 text-xs">
            <span className="font-medium text-foreground">Workflow ID</span>
            <input name="workflowId" required placeholder="Target workflow ID" className={field} />
          </label>
          <label className="block space-y-1 text-xs">
            <span className="font-medium text-foreground">Schedule kind</span>
            <select name="kind" value={kind} onChange={(e) => setKind(e.target.value as 'cron' | 'interval')} className={field}>
              <option value="cron">Cron expression</option>
              <option value="interval">Fixed interval</option>
            </select>
          </label>
          {kind === 'cron' ? (
            <label className="block space-y-1 text-xs">
              <span className="font-medium text-foreground">Cron expression</span>
              <input name="cronExpr" required defaultValue="0 * * * *" placeholder="0 9 * * 1-5" className={field} />
            </label>
          ) : (
            <label className="block space-y-1 text-xs">
              <span className="font-medium text-foreground">Interval (seconds)</span>
              <input name="intervalSeconds" required type="number" min={1} defaultValue={60} className={field} />
            </label>
          )}
          <label className="block space-y-1 text-xs">
            <span className="font-medium text-foreground">Timezone</span>
            <input name="timezone" defaultValue="UTC" placeholder="IANA Timezone (e.g. America/New_York)" className={field} />
          </label>
          <label className="block space-y-1 text-xs">
            <span className="font-medium text-foreground">Missed policy</span>
            <select name="missedPolicy" defaultValue="skip" className={field}>
              <option value="skip">Skip backlog</option>
              <option value="catch_up_one">Catch up latest once</option>
              <option value="catch_up_all">Catch up all (max 24)</option>
            </select>
          </label>
          <label className="block space-y-1 text-xs">
            <span className="font-medium text-foreground">Overlap policy</span>
            <select name="overlapPolicy" defaultValue="skip" className={field}>
              <option value="skip">Skip if running</option>
              <option value="queue">Queue behind active run</option>
            </select>
          </label>
          <label className="block space-y-1 text-xs md:col-span-2">
            <span className="font-medium text-foreground">JSON input (optional)</span>
            <input name="input" placeholder='{"mailbox":"INBOX"}' className={field} />
          </label>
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
