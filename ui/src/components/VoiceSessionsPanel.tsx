import { useCallback, useEffect, useState } from 'react';
import api from '@/api/client';

interface VoiceSession {
  callId: string;
  provider: string;
  externalUserId: string;
  memberId: string;
  roomId?: string;
  status: string;
  consentGranted: boolean;
  retentionExpiresAt: string;
  goalRunId?: string;
  transcript?: string;
  responseText?: string;
  handoffTarget?: string;
  handoffReason?: string;
  updatedAt: string;
}

export function VoiceSessionsPanel({ canManage }: { canManage: boolean }) {
  const [sessions, setSessions] = useState<VoiceSession[]>([]);
  const [error, setError] = useState('');
  const [busy, setBusy] = useState('');

  const load = useCallback(async () => {
    try {
      const { data } = await api.get<VoiceSession[]>('/voice/sessions');
      setSessions(data);
      setError('');
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Failed to load voice sessions');
    }
  }, []);

  useEffect(() => {
    const controller = new AbortController();
    api.get<VoiceSession[]>('/voice/sessions', { signal: controller.signal })
      .then(({ data }) => {
        setSessions(data);
        setError('');
      })
      .catch((err: unknown) => {
        if (!controller.signal.aborted) {
          setError(err instanceof Error ? err.message : 'Failed to load voice sessions');
        }
      });
    return () => controller.abort();
  }, []);

  async function act(callId: string, action: 'cancel' | 'handoff') {
    setBusy(`${callId}:${action}`);
    setError('');
    try {
      const payload = action === 'handoff' ? { target: 'human_operator', reason: 'operator_panel' } : {};
      await api.post(`/voice/sessions/${encodeURIComponent(callId)}/${action}`, payload);
      await load();
    } catch (err) {
      setError(err instanceof Error ? err.message : `Failed to ${action} voice session`);
    } finally {
      setBusy('');
    }
  }

  async function prune() {
    setBusy('prune');
    setError('');
    try {
      await api.post('/voice/sessions/prune', {});
      await load();
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Failed to prune expired sessions');
    } finally {
      setBusy('');
    }
  }

  return (
    <section className="rounded-lg border border-border bg-card p-4 space-y-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div>
          <h2 className="font-semibold">Voice Sessions &amp; Handoffs</h2>
          <p className="text-sm text-muted-foreground">
            Consent-gated interactive calls, bounded goal runs, and human escalation controls.
          </p>
        </div>
        {canManage && (
          <button
            type="button"
            disabled={busy === 'prune'}
            onClick={() => void prune()}
            className="rounded border border-border px-3 py-1 text-xs hover:bg-secondary disabled:opacity-50"
          >
            Prune expired
          </button>
        )}
      </div>
      {error && <p role="alert" className="text-sm text-red-600">{error}</p>}
      {sessions.length === 0 ? (
        <p className="text-sm text-muted-foreground italic">No active or retained voice sessions.</p>
      ) : (
        <div className="divide-y divide-border">
          {sessions.map((vs) => (
            <div key={vs.callId} className="py-3 flex flex-wrap items-start justify-between gap-3 text-sm">
              <div className="space-y-1">
                <div className="flex flex-wrap items-center gap-2">
                  <span className="font-mono font-medium">{vs.callId}</span>
                  <span className="rounded bg-secondary px-1.5 py-0.5 text-[11px] uppercase">{vs.status}</span>
                  <span className="text-xs text-muted-foreground">
                    consent: {vs.consentGranted ? 'granted' : 'required'} · member: {vs.memberId}
                  </span>
                </div>
                {vs.transcript && <p className="text-xs text-foreground">Caller: {vs.transcript}</p>}
                {vs.responseText && <p className="text-xs text-muted-foreground">Reply: {vs.responseText}</p>}
                {vs.handoffTarget && (
                  <p className="text-xs text-amber-700 dark:text-amber-400">
                    Handoff → {vs.handoffTarget}{vs.handoffReason ? ` (${vs.handoffReason})` : ''}
                  </p>
                )}
                <p className="text-[11px] text-muted-foreground">
                  Expires {new Date(vs.retentionExpiresAt).toLocaleString()}
                  {vs.goalRunId ? ` · Goal run ${vs.goalRunId}` : ''}
                </p>
              </div>
              {canManage && !['CANCELED', 'ENDED', 'HANDOFF_REQUESTED'].includes(vs.status) && (
                <div className="flex gap-2">
                  <button
                    type="button"
                    disabled={busy !== ''}
                    onClick={() => void act(vs.callId, 'handoff')}
                    className="rounded border border-border px-2.5 py-1 text-xs hover:bg-secondary disabled:opacity-50"
                  >
                    Handoff
                  </button>
                  <button
                    type="button"
                    disabled={busy !== ''}
                    onClick={() => void act(vs.callId, 'cancel')}
                    className="rounded border border-red-500/40 px-2.5 py-1 text-xs text-red-600 hover:bg-red-500/10 disabled:opacity-50"
                  >
                    Cancel
                  </button>
                </div>
              )}
            </div>
          ))}
        </div>
      )}
    </section>
  );
}
