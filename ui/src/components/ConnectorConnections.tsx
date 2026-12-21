import { useEffect, useState, type FormEvent } from 'react';
import { Link2, RefreshCw, ShieldCheck, Unplug, AlertTriangle } from 'lucide-react';
import { StatusBadge } from '@/components/ui/primitives';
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

const field = 'h-9 rounded-md border border-input bg-background px-3 text-sm text-foreground placeholder:text-muted-foreground focus:outline-none focus:border-primary focus:ring-2 focus:ring-primary/20 transition-colors';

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
    <section className="editorial-card-static space-y-4 p-6 border-t-[2px] border-t-gold">
      <div>
        <h2 className="text-base font-semibold text-foreground flex items-center gap-2">
          <Link2 size={17} className="text-primary" /> Connected Accounts &amp; Consent
        </h2>
        <p className="text-xs text-muted-foreground mt-0.5">
          Manage team and delegated-user OAuth grants, verify granted scopes, reconnect, refresh, or revoke stored tokens.
        </p>
      </div>

      {!canManage && (
        <p role="note" className="rounded-lg border border-border bg-muted/50 px-3.5 py-2 text-xs text-muted-foreground">
          Read-only view: connecting, refreshing, or revoking accounts requires the operator or owner role.
        </p>
      )}

      {message && (
        <div role="alert" className="rounded-lg border border-warning-border bg-warning-bg px-3.5 py-2 text-xs text-warning-text flex items-center gap-2">
          <AlertTriangle size={14} /> {message}
        </div>
      )}

      {items.length === 0 ? (
        <p className="text-xs text-muted-foreground">No connected accounts registered yet.</p>
      ) : (
        <div className="space-y-3">
          {items.map((c) => {
            const needsRecovery = c.computedStatus === 'EXPIRED' || c.computedStatus === 'REVOKED';
            return (
              <div
                key={c.id}
                className={`rounded-lg border p-4 space-y-2 text-xs ${needsRecovery ? 'border-danger-border bg-danger-bg/50' : 'border-border bg-muted/20'}`}
              >
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="flex flex-wrap items-center gap-2">
                    <span className="font-semibold text-sm text-foreground">{c.id}</span>
                    <span className="rounded-md border border-border bg-secondary px-2 py-0.5 uppercase text-[10px] font-semibold text-foreground">
                      {c.provider}
                    </span>
                    <span className="rounded-md border border-border bg-card px-2 py-0.5 text-[10px] font-medium text-muted-foreground">
                      {c.grantType === 'team' ? 'Team grant' : `Delegated (${c.ownerMemberId ?? 'user'})`}
                    </span>
                    <StatusBadge status={c.computedStatus} />
                  </div>
                  {canManage && (
                    <div className="flex flex-wrap items-center gap-1.5">
                      <button type="button" disabled={busy} onClick={() => checkHealth(c.id)} className="inline-flex items-center gap-1 rounded-md border border-border bg-card px-2.5 py-1 font-medium hover:bg-secondary">
                        <ShieldCheck size={12} /> Check
                      </button>
                      <button type="button" disabled={busy} onClick={() => startConnect(c.id)} className="inline-flex items-center gap-1 rounded-md border border-border bg-card px-2.5 py-1 font-medium hover:bg-secondary">
                        <Link2 size={12} /> {c.computedStatus === 'PENDING' ? 'Connect' : 'Reconnect'}
                      </button>
                      {c.hasRefreshToken && (
                        <button type="button" disabled={busy} onClick={() => refreshToken(c.id)} className="inline-flex items-center gap-1 rounded-md border border-border bg-card px-2.5 py-1 font-medium hover:bg-secondary">
                          <RefreshCw size={12} /> Refresh
                        </button>
                      )}
                      {c.computedStatus !== 'REVOKED' && (
                        <button type="button" disabled={busy} onClick={() => revoke(c.id)} className="inline-flex items-center gap-1 rounded-md border border-danger-border bg-danger-bg px-2.5 py-1 font-medium text-danger-text hover:opacity-90">
                          <Unplug size={12} /> Revoke
                        </button>
                      )}
                    </div>
                  )}
                </div>
                {needsRecovery && (
                  <div role="alert" className="rounded-md border border-danger-border bg-danger-bg px-3 py-2 text-danger-text flex items-center gap-2 font-medium">
                    <AlertTriangle size={13} />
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
                  <div className="text-warning-text font-medium">
                    Missing scopes: <span className="font-mono">{c.missingScopes.join(', ')}</span>
                  </div>
                )}
                {c.healthMessage && <div className="text-muted-foreground">{c.healthMessage}</div>}
                <div className="text-muted-foreground tabular-nums">
                  Refresh token: {c.hasRefreshToken ? 'present' : 'none'}
                  {c.expiresAt ? ` · Expires ${new Date(c.expiresAt).toLocaleString()}` : ''}
                </div>
              </div>
            );
          })}
        </div>
      )}

      {canManage && (
        <form onSubmit={register} className="grid grid-cols-1 md:grid-cols-2 gap-3 pt-4 border-t border-border">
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
            <button type="submit" disabled={busy} className="rounded-md bg-primary px-4 py-2 text-xs font-medium text-primary-foreground hover:bg-primary-hover transition-colors">
              Register connector
            </button>
          </div>
        </form>
      )}
    </section>
  );
}
