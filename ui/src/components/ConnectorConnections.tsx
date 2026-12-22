import { useEffect, useState, type FormEvent } from 'react';
import { Link2, RefreshCw, ShieldCheck, Unplug, AlertTriangle, Mail } from 'lucide-react';
import { StatusBadge } from '@/components/ui/primitives';
import { ConfirmDialog } from '@/components/ui/ConfirmDialog';
import { useSession } from '@/context/SessionContext';
import { getCapabilities } from '@/lib/permissions';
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
  mailDestinations?: Record<string, string>;
  status: string;
  computedStatus: string;
  healthMessage?: string;
  expiresAt?: string;
  lastRefreshedAt?: string;
  hasRefreshToken: boolean;
}

const field = 'h-9 w-full rounded-md border border-input bg-background px-3 text-sm text-foreground placeholder:text-muted-foreground focus:outline-none focus:border-primary focus:ring-2 focus:ring-primary/20 transition-colors';

function buildMailDestinations(imapUrl: string, smtpUrl: string): Record<string, string> {
  const out: Record<string, string> = {};
  if (imapUrl.trim()) out['imap.poll'] = imapUrl.trim();
  if (smtpUrl.trim()) out['smtp.send'] = smtpUrl.trim();
  return out;
}

export function ConnectorConnections({ canManage }: { canManage: boolean }) {
  const { role } = useSession();
  const isOwner = !role || getCapabilities(role).isOwner;
  const [items, setItems] = useState<ConnectorGrant[]>([]);
  const [message, setMessage] = useState('');
  const [busy, setBusy] = useState(false);
  const [regProvider, setRegProvider] = useState('google_workspace');
  const [regImap, setRegImap] = useState('');
  const [regSmtp, setRegSmtp] = useState('');
  const [connectDrafts, setConnectDrafts] = useState<Record<string, { imap: string; smtp: string }>>({});
  const [pendingRevoke, setPendingRevoke] = useState<string | null>(null);

  useEffect(() => {
    const controller = new AbortController();
    api.get<ConnectorGrant[]>('/connectors', { signal: controller.signal })
      .then(({ data }) => {
        const list = Array.isArray(data) ? data : [];
        setItems(list);
      })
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
    const provider = String(raw.provider ?? 'google_workspace');
    const mailDestinations = provider === 'imap_smtp' && isOwner
      ? buildMailDestinations(regImap, regSmtp)
      : undefined;

    void run(async () => {
      const payload: Record<string, unknown> = {
        id: String(raw.id ?? '').trim(),
        provider,
        grantType: String(raw.grantType ?? 'team'),
        accountLabel: String(raw.accountLabel ?? '').trim(),
        authUrl: String(raw.authUrl ?? '').trim(),
        tokenUrl: String(raw.tokenUrl ?? '').trim(),
        clientId: String(raw.clientId ?? '').trim(),
        clientSecretRef: String(raw.clientSecretRef ?? '').trim() || undefined,
        requestedScopes,
      };
      if (mailDestinations && Object.keys(mailDestinations).length > 0) {
        payload.mailDestinations = mailDestinations;
      }
      const { data } = await api.post<ConnectorGrant>('/connectors', payload);
      setItems((prev) => [...prev.filter((c) => c.id !== data.id), data].sort((a, b) => a.id.localeCompare(b.id)));
      form.reset();
      setRegProvider('google_workspace');
      setRegImap('');
      setRegSmtp('');
    });
  }

  function startConnect(c: ConnectorGrant) {
    if (c.provider === 'imap_smtp') {
      const draft = connectDrafts[c.id] ?? {
        imap: c.mailDestinations?.['imap.poll'] ?? '',
        smtp: c.mailDestinations?.['smtp.send'] ?? '',
      };
      const mailDestinations = buildMailDestinations(draft.imap, draft.smtp);
      if (Object.keys(mailDestinations).length === 0) {
        setMessage('Mail consent requires at least one owner-approved endpoint (imaps://host:port, smtps://host:port, or smtp+starttls://host:port).');
        return;
      }
      if (!isOwner && Object.keys(c.mailDestinations ?? {}).length === 0) {
        setMessage('Initial mailbox endpoint enrollment requires the owner role.');
        return;
      }
      void run(async () => {
        const body = isOwner ? { mailDestinations } : undefined;
        const { data } = await api.post<{ authorizationUrl: string }>(
          `/connectors/${encodeURIComponent(c.id)}/connect`,
          body,
        );
        if (data.authorizationUrl) {
          window.location.assign(data.authorizationUrl);
        }
      });
      return;
    }

    void run(async () => {
      const { data } = await api.post<{ authorizationUrl: string }>(`/connectors/${encodeURIComponent(c.id)}/connect`);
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

  function confirmRevoke() {
    if (!pendingRevoke) return;
    const id = pendingRevoke;
    setPendingRevoke(null);
    void run(async () => {
      const { data } = await api.post<ConnectorGrant>(`/connectors/${encodeURIComponent(id)}/revoke`);
      setItems((prev) => prev.map((c) => (c.id === id ? data : c)));
    });
  }

  return (
    <section className="editorial-card-static space-y-4 p-4 sm:p-6 border-t-[2px] border-t-gold">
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
          <AlertTriangle size={14} className="shrink-0" /> <span>{message}</span>
        </div>
      )}

      {items.length === 0 ? (
        <p className="text-xs text-muted-foreground">No connected accounts registered yet.</p>
      ) : (
        <div className="space-y-3">
          {items.map((c) => {
            const isMail = c.provider === 'imap_smtp';
            const mailNeedsEnrollment = isMail && (
              !c.mailDestinations ||
              Object.keys(c.mailDestinations).length === 0 ||
              (c.healthMessage ?? '').toLowerCase().includes('reviewed endpoint enrollment')
            );
            const needsRecovery = c.computedStatus === 'EXPIRED' || c.computedStatus === 'REVOKED';
            const draft = connectDrafts[c.id] ?? {
              imap: c.mailDestinations?.['imap.poll'] ?? '',
              smtp: c.mailDestinations?.['smtp.send'] ?? '',
            };
            return (
              <div
                key={c.id}
                className={`rounded-lg border p-4 space-y-2.5 text-xs ${needsRecovery || mailNeedsEnrollment ? 'border-danger-border bg-danger-bg/40' : 'border-border bg-muted/20'}`}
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
                    {mailNeedsEnrollment && (
                      <StatusBadge tone="warning">Re-enroll required</StatusBadge>
                    )}
                  </div>
                  {canManage && (
                    <div className="flex flex-wrap items-center gap-1.5">
                      <button type="button" disabled={busy} onClick={() => checkHealth(c.id)} className="inline-flex items-center gap-1 rounded-md border border-border bg-card px-2.5 py-1 font-medium hover:bg-secondary">
                        <ShieldCheck size={12} /> Check
                      </button>
                      <button
                        type="button"
                        disabled={busy || (mailNeedsEnrollment && !isOwner)}
                        onClick={() => startConnect(c)}
                        className="inline-flex items-center gap-1 rounded-md border border-border bg-card px-2.5 py-1 font-medium hover:bg-secondary disabled:opacity-50"
                      >
                        <Link2 size={12} /> {c.computedStatus === 'PENDING' ? 'Connect' : mailNeedsEnrollment ? 'Re-enroll' : 'Reconnect'}
                      </button>
                      {c.hasRefreshToken && (
                        <button type="button" disabled={busy} onClick={() => refreshToken(c.id)} className="inline-flex items-center gap-1 rounded-md border border-border bg-card px-2.5 py-1 font-medium hover:bg-secondary">
                          <RefreshCw size={12} /> Refresh
                        </button>
                      )}
                      {c.computedStatus !== 'REVOKED' && (
                        <button type="button" disabled={busy} onClick={() => setPendingRevoke(c.id)} className="inline-flex items-center gap-1 rounded-md border border-danger-border bg-danger-bg px-2.5 py-1 font-medium text-danger-text hover:opacity-90">
                          <Unplug size={12} /> Revoke
                        </button>
                      )}
                    </div>
                  )}
                </div>
                {needsRecovery && (
                  <div role="alert" className="rounded-md border border-danger-border bg-danger-bg px-3 py-2 text-danger-text flex items-center gap-2 font-medium">
                    <AlertTriangle size={13} className="shrink-0" />
                    <span>
                      {c.computedStatus === 'EXPIRED'
                        ? 'Grant expired. Click Refresh (if available) or Reconnect to restore access.'
                        : 'Grant revoked or credential missing. Click Reconnect to authorize a new token.'}
                    </span>
                  </div>
                )}
                {mailNeedsEnrollment && (
                  <div role="alert" className="rounded-md border border-warning-border bg-warning-bg px-3 py-2 text-warning-text flex items-start gap-2">
                    <Mail size={13} className="shrink-0 mt-0.5" />
                    <span>
                      Owner-approved mailbox endpoints are required before consent. Token refresh does not enroll a new destination; {isOwner ? 'review the endpoints below and click Re-enroll.' : 'ask an owner to enroll and complete consent.'}
                    </span>
                  </div>
                )}
                {isMail && canManage && isOwner && (
                  <div className="grid grid-cols-1 md:grid-cols-2 gap-2.5 rounded-md border border-border bg-background/70 p-3">
                    <label className="block space-y-1">
                      <span className="font-medium text-foreground">IMAP endpoint (<code>imap.poll</code>)</span>
                      <input
                        type="text"
                        placeholder="imaps://imap.example.com:993"
                        value={draft.imap}
                        aria-describedby={`mail-help-${c.id}`}
                        onChange={(e) => setConnectDrafts((prev) => ({ ...prev, [c.id]: { ...draft, imap: e.target.value } }))}
                        className={field}
                      />
                    </label>
                    <label className="block space-y-1">
                      <span className="font-medium text-foreground">SMTP endpoint (<code>smtp.send</code>)</span>
                      <input
                        type="text"
                        placeholder="smtps://smtp.example.com:465"
                        value={draft.smtp}
                        aria-describedby={`mail-help-${c.id}`}
                        onChange={(e) => setConnectDrafts((prev) => ({ ...prev, [c.id]: { ...draft, smtp: e.target.value } }))}
                        className={field}
                      />
                    </label>
                    <p id={`mail-help-${c.id}`} className="md:col-span-2 text-[11px] text-muted-foreground">
                      Use TLS transports (<code>imaps://</code>, <code>smtps://</code>, or <code>smtp+starttls://</code>) with explicit host and port.
                    </p>
                  </div>
                )}
                {isMail && c.mailDestinations && Object.keys(c.mailDestinations).length > 0 && (
                  <div className="text-muted-foreground">
                    Enrolled mail endpoints:{' '}
                    <span className="font-mono text-foreground">
                      {Object.entries(c.mailDestinations).map(([k, v]) => `${k}=${v}`).join(', ')}
                    </span>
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
          <label className="block space-y-1 text-xs">
            <span className="font-medium text-foreground">Connector ID</span>
            <input name="id" required placeholder="Connector ID (e.g. gws-ops)" className={field} />
          </label>
          <label className="block space-y-1 text-xs">
            <span className="font-medium text-foreground">Provider</span>
            <select
              name="provider"
              value={regProvider}
              onChange={(e) => setRegProvider(e.target.value)}
              className={field}
            >
              <option value="google_workspace">Google Workspace</option>
              <option value="slack">Slack</option>
              <option value="discord">Discord</option>
              <option value="whatsapp">WhatsApp Business</option>
              <option value="imap_smtp">IMAP / SMTP</option>
              <option value="generic_oauth">Generic OAuth</option>
            </select>
          </label>
          <label className="block space-y-1 text-xs">
            <span className="font-medium text-foreground">Grant type</span>
            <select name="grantType" defaultValue="team" className={field}>
              <option value="team">Team grant</option>
              <option value="delegated_user">Delegated user grant</option>
            </select>
          </label>
          <label className="block space-y-1 text-xs">
            <span className="font-medium text-foreground">Account label (optional)</span>
            <input name="accountLabel" placeholder="Account label (e.g. ops@company.com)" className={field} />
          </label>
          <label className="block space-y-1 text-xs">
            <span className="font-medium text-foreground">Authorization URL</span>
            <input name="authUrl" required type="url" placeholder="Authorization URL (HTTPS)" className={field} />
          </label>
          <label className="block space-y-1 text-xs">
            <span className="font-medium text-foreground">Token URL</span>
            <input name="tokenUrl" required type="url" placeholder="Token URL (HTTPS)" className={field} />
          </label>
          <label className="block space-y-1 text-xs">
            <span className="font-medium text-foreground">OAuth Client ID</span>
            <input name="clientId" required placeholder="OAuth Client ID" className={field} />
          </label>
          <label className="block space-y-1 text-xs">
            <span className="font-medium text-foreground">Vault Client Secret ID (optional)</span>
            <input name="clientSecretRef" placeholder="Vault Client Secret ID (optional)" className={field} />
          </label>
          <label className="block space-y-1 text-xs md:col-span-2">
            <span className="font-medium text-foreground">Requested scopes</span>
            <input name="requestedScopes" required placeholder="Scopes (comma or space separated)" className={field} />
          </label>
          {regProvider === 'imap_smtp' && (
            isOwner ? (
              <>
                <label className="block space-y-1 text-xs">
                  <span className="font-medium text-foreground">Approved IMAP endpoint (optional)</span>
                  <input value={regImap} onChange={(e) => setRegImap(e.target.value)} placeholder="imaps://imap.example.com:993" className={field} />
                </label>
                <label className="block space-y-1 text-xs">
                  <span className="font-medium text-foreground">Approved SMTP endpoint (optional)</span>
                  <input value={regSmtp} onChange={(e) => setRegSmtp(e.target.value)} placeholder="smtps://smtp.example.com:465" className={field} />
                </label>
              </>
            ) : (
              <p className="md:col-span-2 text-xs text-warning-text">
                Mailbox endpoints must be reviewed and enrolled by an owner before consent.
              </p>
            )
          )}
          <div className="md:col-span-2">
            <button type="submit" disabled={busy} className="rounded-md bg-primary px-4 py-2 text-xs font-medium text-primary-foreground hover:bg-primary-hover transition-colors">
              Register connector
            </button>
          </div>
        </form>
      )}

      <ConfirmDialog
        open={pendingRevoke !== null}
        onOpenChange={(open) => { if (!open) setPendingRevoke(null); }}
        title="Revoke connector grant?"
        description={`Revoking "${pendingRevoke ?? ''}" removes its stored tokens immediately. Workflows relying on this account will require fresh consent.`}
        confirmLabel="Revoke grant"
        onConfirm={confirmRevoke}
      />
    </section>
  );
}
