import { useCallback, useEffect, useState, type FormEvent, type ReactNode } from 'react';
import { Layers, Lock, Sun, Moon, AlertCircle, Loader2, ShieldCheck } from 'lucide-react';
import { useTheme } from '@/hooks/useTheme';
import { SessionContext, type SessionInfo } from '@/context/SessionContext';
import api, { setCSRFToken } from '@/api/client';

interface SessionResponse {
  authenticated: boolean;
  role?: string;
  memberId?: string;
  workspaceId?: string;
  membersEnabled?: boolean;
  composeEditing?: boolean;
  csrfToken: string;
  ssoEnabled: boolean;
}

export function SessionGate({ children }: { children: ReactNode }) {
  const [session, setSession] = useState<Omit<SessionInfo, 'signOut'>>({
    authenticated: false,
    role: '',
    memberId: '',
    workspaceId: 'default',
    membersEnabled: false,
    composeEditing: false,
    csrfToken: '',
    ssoEnabled: false,
  });

  const signOut = useCallback(async () => {
    try {
      await api.delete('/session');
    } finally {
      setCSRFToken('');
      setSession({
        authenticated: false,
        role: '',
        memberId: '',
        workspaceId: 'default',
        membersEnabled: false,
        composeEditing: false,
        csrfToken: '',
        ssoEnabled: session.ssoEnabled,
      });
    }
  }, [session.ssoEnabled]);
  const [loaded, setLoaded] = useState(false);
  const [key, setKey] = useState('');
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const { theme, toggleTheme } = useTheme();

  useEffect(() => {
    const controller = new AbortController();
    const expired = () => {
      setCSRFToken('');
      setSession((prev) => ({ ...prev, authenticated: false, role: '', csrfToken: '' }));
    };
    window.addEventListener('orchestrator:session-expired', expired);
    api.get<SessionResponse>('/session', { signal: controller.signal }).then(({ data }) => {
      if (controller.signal.aborted) return;
      setCSRFToken(data.csrfToken);
      setSession({
        authenticated: data.authenticated,
        role: data.role ?? '',
        memberId: data.memberId ?? '',
        workspaceId: data.workspaceId ?? 'default',
        membersEnabled: Boolean(data.membersEnabled),
        composeEditing: Boolean(data.composeEditing),
        csrfToken: data.csrfToken,
        ssoEnabled: data.ssoEnabled,
      });
      setLoaded(true);
    }).catch((err: unknown) => {
      if (controller.signal.aborted) return;
      setError(err instanceof Error ? err.message : 'Unable to reach the server');
      setLoaded(true);
    });
    return () => {
      controller.abort();
      window.removeEventListener('orchestrator:session-expired', expired);
    };
  }, []);

  async function signIn(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    setBusy(true);
    setError('');
    try {
      const { data } = await api.post<SessionResponse>('/session', { apiKey: key });
      setCSRFToken(data.csrfToken);
      setKey('');
      setSession({
        authenticated: data.authenticated,
        role: data.role ?? '',
        memberId: data.memberId ?? '',
        workspaceId: data.workspaceId ?? 'default',
        membersEnabled: Boolean(data.membersEnabled),
        composeEditing: Boolean(data.composeEditing),
        csrfToken: data.csrfToken,
        ssoEnabled: data.ssoEnabled,
      });
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Sign-in failed');
    } finally {
      setBusy(false);
    }
  }

  if (session.authenticated) {
    return (
      <SessionContext.Provider value={{ ...session, signOut }}>
        {children}
      </SessionContext.Provider>
    );
  }
  if (!loaded) {
    return (
      <main className="min-h-screen flex flex-col items-center justify-center gap-3 bg-background text-muted-foreground p-6" role="status">
        <Loader2 size={20} className="animate-spin text-primary" />
        <span className="font-mono text-xs uppercase tracking-widest">Connecting to Orchestrator…</span>
      </main>
    );
  }

  return (
    <main className="min-h-screen grid grid-cols-1 lg:grid-cols-12 bg-background">
      {/* Left Editorial Brand Cover */}
      <aside className="session-cover hidden lg:flex lg:col-span-6 xl:col-span-7 flex-col justify-between p-12 xl:p-16 text-[#f3efe6] relative overflow-hidden">
        <div
          aria-hidden="true"
          className="absolute inset-0 opacity-[0.09]"
          style={{
            backgroundImage:
              'linear-gradient(to right, #f3efe6 1px, transparent 1px), linear-gradient(to bottom, #f3efe6 1px, transparent 1px)',
            backgroundSize: '48px 48px',
          }}
        />
        <div aria-hidden="true" className="absolute inset-0 paper-grain opacity-[0.06] pointer-events-none" />

        <div className="relative flex items-center justify-between">
          <div className="flex items-center gap-3">
            <div className="w-9 h-9 rounded-sm bg-gradient-to-br from-[#f8f4eb] to-[#e4dac4] text-[#0b342c] flex items-center justify-center shadow-[0_8px_20px_-6px_rgba(0,0,0,0.45)] ring-1 ring-[#e5c68f]/40">
              <Layers size={17} />
            </div>
            <div className="font-display text-lg font-medium tracking-tight text-[#fdfbf7]">LLM Orchestrator</div>
          </div>
          <span className="font-mono text-[10px] uppercase tracking-[0.16em] text-[#e5c68f] border border-[#e5c68f]/35 bg-[#e5c68f]/10 px-2.5 py-1 rounded-sm">
            Control Plane
          </span>
        </div>

        <div className="relative space-y-9 max-w-xl">
          <div className="space-y-4">
            <div className="inline-flex items-center gap-2.5 font-mono text-[10px] uppercase tracking-[0.22em] text-[#e5c68f]">
              <span className="w-6 h-px bg-[#e5c68f]/70" aria-hidden="true" />
              Control Plane · Durable Execution
            </div>
            <h2 className="font-display text-4xl xl:text-[48px] font-medium leading-[1.06] tracking-[-0.025em] text-[#fdfbf7]">
              Quiet precision for multi-agent pipelines that cannot fail silently.
            </h2>
            <p className="text-[14px] leading-relaxed text-[#d2e4dd] max-w-md">
              Compose deterministic DAGs, gate sensitive actions behind attributable approvals, route across hosted or local models, and resume interrupted runs from saved checkpoints.
            </p>
          </div>

          <div className="rounded-md border border-[#f3efe6]/15 bg-[#071f1a]/45 backdrop-blur-sm p-5 shadow-[0_20px_50px_-24px_rgba(0,0,0,0.65)] max-w-md">
            <div className="flex items-center justify-between font-mono text-[10px] uppercase tracking-[0.16em] text-[#9ecab9] mb-3.5">
              <span>Execution Schematic</span>
              <span className="text-[#e5c68f]">3 stages · gated</span>
            </div>
            <svg aria-hidden="true" viewBox="0 0 420 96" className="w-full h-24" fill="none">
              <path d="M84 48 H144" stroke="#7ec7b0" strokeWidth="1.5" strokeDasharray="4 4" />
              <path d="M250 48 C274 48 274 22 298 22" stroke="#7ec7b0" strokeWidth="1.5" />
              <path d="M250 48 C274 48 274 74 298 74" stroke="#e5c68f" strokeWidth="1.5" strokeDasharray="3 3" />
              <rect x="4" y="26" width="80" height="44" rx="4" stroke="#f3efe6" strokeOpacity="0.45" strokeWidth="1.1" fill="#0f493e" />
              <circle cx="20" cy="48" r="4.5" fill="#7ec7b0" />
              <text x="32" y="51" fill="#e9f3ef" fontSize="9.5" fontFamily="IBM Plex Mono, monospace">INGEST</text>
              <rect x="144" y="22" width="106" height="52" rx="4" stroke="#7ec7b0" strokeOpacity="0.7" strokeWidth="1.2" fill="#125547" />
              <text x="158" y="44" fill="#fdfbf7" fontSize="10" fontFamily="IBM Plex Mono, monospace" fontWeight="600">SYNTHESIZE</text>
              <line x1="158" y1="56" x2="226" y2="56" stroke="#9ecab9" strokeOpacity="0.65" strokeWidth="1.5" />
              <rect x="298" y="6" width="116" height="32" rx="4" stroke="#7ec7b0" strokeWidth="1.1" fill="#0f493e" />
              <circle cx="313" cy="22" r="3.5" fill="#7ec7b0" />
              <text x="323" y="25" fill="#e9f3ef" fontSize="9.5" fontFamily="IBM Plex Mono, monospace">ARCHIVE</text>
              <rect x="298" y="58" width="116" height="32" rx="4" stroke="#e5c68f" strokeWidth="1.2" fill="rgba(229,198,143,0.12)" />
              <circle cx="313" cy="74" r="3.5" fill="#e5c68f" />
              <text x="323" y="77" fill="#f7e6c4" fontSize="9.5" fontFamily="IBM Plex Mono, monospace">APPROVAL</text>
            </svg>
          </div>
        </div>

        <div className="relative grid grid-cols-3 gap-4 border-t border-[#f3efe6]/15 pt-6 font-mono text-[10px] tracking-[0.08em] uppercase text-[#a8cec0]">
          {[
            { num: '01 · Isolated', desc: 'Workspace schemas & RBAC' },
            { num: '02 · Governed', desc: 'Vault grants & action ledger' },
            { num: '03 · Durable', desc: 'Checkpointed run recovery' },
          ].map((pillar) => (
            <div key={pillar.num} className="rounded-sm border border-[#f3efe6]/10 bg-[#ffffff]/[0.03] px-3.5 py-3">
              <div className="text-[#e5c68f] mb-1">{pillar.num}</div>
              <div className="normal-case tracking-normal text-[11.5px] font-sans text-[#cde0d8]">{pillar.desc}</div>
            </div>
          ))}
        </div>
      </aside>

      {/* Right Sign-In Column */}
      <section className="lg:col-span-6 xl:col-span-5 relative flex flex-col justify-center p-6 sm:p-12 workspace-canvas">
        <button
          type="button"
          onClick={toggleTheme}
          aria-label={theme === 'light' ? 'Switch to dark mode' : 'Switch to light mode'}
          className="absolute top-6 right-6 inline-flex items-center gap-1.5 h-8 px-2.5 rounded-md border border-border bg-card text-xs font-medium text-muted-foreground hover:text-foreground hover:bg-secondary transition-all shadow-[var(--shadow-card)]"
        >
          {theme === 'light' ? <Moon size={13} className="text-gold" /> : <Sun size={13} className="text-gold" />}
          <span>{theme === 'light' ? 'Dark' : 'Light'}</span>
        </button>

        <div className="w-full max-w-[400px] mx-auto editorial-card-static overflow-hidden">
          <div className="h-[3px] w-full bg-gradient-to-r from-primary via-gold to-primary" />
          <div className="p-8 space-y-7">
            <div className="space-y-2.5">
              <div className="lg:hidden flex items-center gap-2 mb-4">
                <div className="w-8 h-8 rounded-sm bg-gradient-to-br from-primary to-primary-hover text-primary-foreground flex items-center justify-center shadow-[var(--shadow-primary)]">
                  <Layers size={14} />
                </div>
                <span className="font-display text-base font-semibold text-foreground">LLM Orchestrator</span>
              </div>
              <div className="inline-flex items-center gap-2 font-mono text-[10px] uppercase tracking-[0.16em] text-muted-foreground">
                <span aria-hidden="true" className="w-3.5 h-px bg-gold inline-block" />
                Workspace Access
              </div>
              <h1 className="font-display text-[32px] font-medium leading-[1.08] tracking-[-0.025em] text-foreground">
                Sign in to Orchestrator
              </h1>
              <p className="text-[13px] text-muted-foreground leading-relaxed">
                Enter your workspace API key{session.ssoEnabled ? ' or authenticate via your identity provider' : ''} to open the control room.
              </p>
            </div>

            <form onSubmit={signIn} className="space-y-5">
              {session.ssoEnabled && (
                <>
                  <a
                    className="w-full h-10 inline-flex items-center justify-center gap-2 rounded-md border border-border-strong bg-secondary/40 px-3 text-sm font-medium text-foreground hover:bg-secondary transition-colors"
                    href="/api/v1/sso/start"
                  >
                    <ShieldCheck size={15} className="text-primary" />
                    Sign in with SSO
                  </a>
                  <div className="flex items-center gap-3 font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
                    <span className="flex-1 border-t border-border" />
                    <span>or key auth</span>
                    <span className="flex-1 border-t border-border" />
                  </div>
                </>
              )}

              <label className="block space-y-2 text-sm">
                <span className="font-mono text-[11px] uppercase tracking-[0.1em] text-muted-foreground flex items-center gap-1.5">
                  <Lock size={11} className="text-gold" />
                  API key
                </span>
                <input
                  type="password"
                  value={key}
                  onChange={(event) => setKey(event.target.value)}
                  required
                  autoComplete="current-password"
                  placeholder="Paste workspace or member key"
                  className="w-full h-10 rounded-md border border-input bg-background px-3.5 text-sm text-foreground placeholder:text-muted-foreground focus:outline-none focus:bg-card focus:border-primary focus:ring-2 focus:ring-primary/20 transition-all shadow-[inset_0_1px_2px_rgba(25,23,20,0.05)]"
                />
              </label>

              {error && (
                <div role="alert" className="rounded-md border border-danger-border bg-danger-bg px-3.5 py-2.5 text-xs text-danger-text flex items-start gap-2">
                  <AlertCircle size={14} className="shrink-0 mt-0.5" />
                  <span>{error}</span>
                </div>
              )}

              <button
                type="submit"
                disabled={busy}
                className="btn-primary w-full h-10 inline-flex items-center justify-center gap-2 rounded-md bg-primary px-4 text-sm font-medium text-primary-foreground hover:bg-primary-hover transition-all disabled:opacity-50"
              >
                {busy && <Loader2 size={14} className="animate-spin" />}
                {busy ? 'Signing in…' : 'Sign in'}
              </button>
            </form>

            <div className="flex flex-wrap items-center gap-x-3 gap-y-1.5 font-mono text-[10px] text-muted-foreground tracking-wide border-t border-border pt-4">
              <span>HttpOnly session</span>
              <span className="text-gold">·</span>
              <span>CSRF protected</span>
              <span className="text-gold">·</span>
              <span>Secret redaction</span>
            </div>
          </div>
        </div>
      </section>
    </main>
  );
}
