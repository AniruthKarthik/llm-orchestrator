import { useEffect, useState, type FormEvent } from 'react';
import { Link2, RefreshCw, ShieldCheck, Unplug, AlertTriangle } from 'lucide-react';
import api from '@/api/client';

interface ConnectorGrant {
  id: string;
  provider: string;
  grantType: 'team' | 'delegated_user';
  ownerMemberId?: string;
  accountLabel?: string;
  authUrl: string;
  tokenUrl: string;
  clientId: string;
  clientSecretRef?: string;
  requestedScopes: string[];
  grantedScopes?: string[];
  missingScopes?: string[];
  status: string;
  computedStatus: string;
  healthMessage?: string;
  expiresAt?: string;
  lastRefreshedAt?: string;
  hasRefreshToken: boolean;
}

const field = 'rounded-md border border-border bg-background px-3 py-2 text-sm';

export function ConnectorConnections({ canManage }: { canManage: boolean }) {
  const [items, setItems] = useState<ConnectorGrant[]>([]);
  const [message, setMessage] = useState('');
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    const controller = new AbortController();
    api.get<ConnectorGrant[]>('/connectors', { signal: controller.signal })
      .then(({ data }) => setItems(Array.isArray(data) ? data : []))
      .catch((err) => {
        if (!controller.signal.aborted) setMessage(err instanceof Error ? err.message : 'Unable to load connectors');
      });
    return () => controller.abort();
  }, []);

  async function run(action: () => Promise<void>) {
    setBusy(true);
    setMessage('');
    try {
      await action();
    } catch (err) {
      setMessage(err instanceof Error ? err.message : 'Connector action failed');
    } finally {
      setBusy(false);
    }
  }

  function register(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const form = event.currentTarget;
    const raw = Object.fromEntries(new FormData(form));
    const requestedScopes = String(raw.requestedScopes ?? '')
      .split(/[\s,]+/)
      .map((s) => s.trim())
      .filter(Boolean);
    void run(async () => {
      const { data } = await api.post<ConnectorGrant>('/connectors', {
        id: String(raw.id ?? '').trim(),
        provider: String(raw.provider ?? 'google_workspace'),
        grantType: String(raw.grantType ?? 'team'),
        accountLabel: String(raw.accountLabel ?? '').trim(),
        authUrl: String(raw.authUrl ?? '').trim(),
        tokenUrl: String(raw.tokenUrl ?? '').trim(),
        clientId: String(raw.clientId ?? '').trim(),
        clientSecretRef: String(raw.clientSecretRef ?? '').trim() || undefined,
        requestedScopes,
      });
      setItems((prev) => [...prev.filter((c) => c.id !== data.id), data].sort((a, b) => a.id.localeCompare(b.id)));
      form.reset();
    });
  }

  function startConnect(id: string) {
    void run(async () => {
      const { data } = await api.post<{ authorizationUrl: string }>(`/connectors/${encodeURIComponent(id)}/connect`);
      if (data.authorizationUrl) {
        window.location.assign(data.authorizationUrl);
      }
    });
  }

  function checkHealth(id: string) {
    void run(async () => {
      const { data } = await api.get<ConnectorGrant>(`/connectors/${encodeURIComponent(id)}/health`);
      setItems((prev) => prev.map((c) => (c.id === id ? data : c)));
    });
  }

  function refreshToken(id: string) {
    void run(async () => {
      const { data } = await api.post<ConnectorGrant>(`/connectors/${encodeURIComponent(id)}/refresh`);
      setItems((prev) => prev.map((c) => (c.id === id ? data : c)));
    });
  }

  function revoke(id: string) {
    if (!window.confirm(`Revoke connector grant "${id}" and delete its stored tokens?`)) return;
    void run(async () => {
      const { data } = await api.post<ConnectorGrant>(`/connectors/${encodeURIComponent(id)}/revoke`);
      setItems((prev) => prev.map((c) => (c.id === id ? data : c)));
    });
  }

  return (
    <section className="space-y-4 rounded-lg border border-border bg-card p-5">
      <div>
        <h2 className="text-lg font-semibold flex items-center gap-2">
          <Link2 size={18} className="text-primary" /> Connected Accounts &amp; Consent
        </h2>
        <p className="text-sm text-muted-foreground">
          Manage team and delegated-user OAuth grants, verify granted scopes, reconnect, refresh, or revoke stored tokens.
        </p>
      </div>

      {!canManage && (
        <p role="note" className="rounded border border-border bg-muted/40 px-3 py-2 text-xs text-muted-foreground">
          Read-only view: connecting, refreshing, or revoking accounts requires the operator or owner role.
        </p>
      )}

      {message && (
        <div role="alert" className="rounded border border-amber-500/30 bg-amber-500/10 px-3 py-2 text-xs text-amber-700 dark:text-amber-300 flex items-center gap-2">
          <AlertTriangle size={14} /> {message}
        </div>
      )}

      {items.length === 0 ? (
        <p className="text-sm text-muted-foreground">No connected accounts registered yet.</p>
      ) : (
        <div className="space-y-3">
          {items.map((c) => {
            const healthy = c.computedStatus === 'CONNECTED';
            const needsRecovery = c.computedStatus === 'EXPIRED' || c.computedStatus === 'REVOKED';
            return (
              <div key={c.id} className={`rounded-md border p-4 space-y-2 text-xs ${needsRecovery ? 'border-red-500/40 bg-red-500/5' : 'border-border'}`}>
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="flex items-center gap-2">
                    <span className="font-semibold text-sm text-foreground">{c.id}</span>
                    <span className="rounded-full border border-border bg-secondary px-2 py-0.5 uppercase text-[10px] font-semibold">
                      {c.provider}
                    </span>
                    <span className="rounded-full border border-border bg-secondary px-2 py-0.5 text-[10px] font-medium">
                      {c.grantType === 'team' ? 'Team grant' : `Delegated (${c.ownerMemberId ?? 'user'})`}
                    </span>
                    <span className={`rounded-full px-2 py-0.5 text-[10px] font-bold uppercase ${healthy ? 'bg-emerald-500/15 text-emerald-700 dark:text-emerald-300' : needsRecovery ? 'bg-red-500/15 text-red-700 dark:text-red-300' : 'bg-amber-500/15 text-amber-700 dark:text-amber-300'}`}>
                      {c.computedStatus}
                    </span>
                  </div>
                  {canManage && (
                    <div className="flex flex-wrap items-center gap-2">
                      <button type="button" disabled={busy} onClick={() => checkHealth(c.id)} className="inline-flex items-center gap-1 rounded border border-border px-2.5 py-1 hover:bg-secondary">
                        <ShieldCheck size={12} /> Check
                      </button>
                      <button type="button" disabled={busy} onClick={() => startConnect(c.id)} className="inline-flex items-center gap-1 rounded border border-border px-2.5 py-1 hover:bg-secondary">
                        <Link2 size={12} /> {c.computedStatus === 'PENDING' ? 'Connect' : 'Reconnect'}
                      </button>
                      {c.hasRefreshToken && (
                        <button type="button" disabled={busy} onClick={() => refreshToken(c.id)} className="inline-flex items-center gap-1 rounded border border-border px-2.5 py-1 hover:bg-secondary">
                          <RefreshCw size={12} /> Refresh
                        </button>
                      )}
                      {c.computedStatus !== 'REVOKED' && (
                        <button type="button" disabled={busy} onClick={() => revoke(c.id)} className="inline-flex items-center gap-1 rounded border border-red-500/30 px-2.5 py-1 text-red-600 hover:bg-red-500/10">
                          <Unplug size={12} /> Revoke
                        </button>
                      )}
                    </div>
                  )}
                </div>
                {needsRecovery && (
                  <div role="alert" className="rounded border border-red-500/30 bg-red-500/10 px-2.5 py-1.5 text-red-700 dark:text-red-300 flex items-center gap-1.5">
                    <AlertTriangle size={12} />
                    {c.computedStatus === 'EXPIRED'
                      ? 'Grant expired. Click Refresh (if available) or Reconnect to restore access.'
                      : 'Grant revoked or credential missing. Click Reconnect to authorize a new token.'}
                  </div>
                )}
                {c.accountLabel && <div className="text-muted-foreground">Account: <span className="text-foreground">{c.accountLabel}</span></div>}
                <div className="text-muted-foreground">
                  Requested scopes: <span className="font-mono text-foreground">{c.requestedScopes.join(', ')}</span>
                </div>
                <div className="text-muted-foreground">
                  Granted scopes: <span className="font-mono text-foreground">{c.grantedScopes && c.grantedScopes.length > 0 ? c.grantedScopes.join(', ') : 'none'}</span>
                </div>
                {c.missingScopes && c.missingScopes.length > 0 && (
                  <div className="text-amber-700 dark:text-amber-300">
                    Missing scopes: <span className="font-mono">{c.missingScopes.join(', ')}</span>
                  </div>
                )}
                {c.healthMessage && <div className="text-muted-foreground">{c.healthMessage}</div>}
                <div className="text-muted-foreground">
                  Refresh token: {c.hasRefreshToken ? 'present' : 'none'}
                  {c.expiresAt ? ` · Expires ${new Date(c.expiresAt).toLocaleString()}` : ''}
                </div>
              </div>
            );
          })}
        </div>
      )}

      {canManage && (
        <form onSubmit={register} className="grid grid-cols-1 md:grid-cols-2 gap-3 pt-3 border-t border-border">
          <input name="id" required placeholder="Connector ID (e.g. gws-ops)" className={field} />
          <select name="provider" defaultValue="google_workspace" className={field}>
            <option value="google_workspace">Google Workspace</option>
            <option value="slack">Slack</option>
            <option value="discord">Discord</option>
            <option value="whatsapp">WhatsApp Business</option>
            <option value="imap_smtp">IMAP / SMTP</option>
            <option value="generic_oauth">Generic OAuth</option>
          </select>
          <select name="grantType" defaultValue="team" className={field}>
            <option value="team">Team grant</option>
            <option value="delegated_user">Delegated user grant</option>
          </select>
          <input name="accountLabel" placeholder="Account label (e.g. ops@company.com)" className={field} />
          <input name="authUrl" required type="url" placeholder="Authorization URL (HTTPS)" className={field} />
          <input name="tokenUrl" required type="url" placeholder="Token URL (HTTPS)" className={field} />
          <input name="clientId" required placeholder="OAuth Client ID" className={field} />
          <input name="clientSecretRef" placeholder="Vault Client Secret ID (optional)" className={field} />
          <input name="requestedScopes" required placeholder="Scopes (comma or space separated)" className={`${field} md:col-span-2`} />
          <div className="md:col-span-2">
            <button type="submit" disabled={busy} className="rounded-md bg-primary px-4 py-2 text-sm font-medium text-primary-foreground hover:opacity-90">
              Register connector
            </button>
          </div>
        </form>
      )}
    </section>
  );
}

