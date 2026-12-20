import { useEffect, useState, type FormEvent, type ReactNode } from 'react';
import api, { setCSRFToken } from '@/api/client';

interface Session {
  authenticated: boolean;
  csrfToken: string;
  ssoEnabled: boolean;
}

export function SessionGate({ children }: { children: ReactNode }) {
  const [authenticated, setAuthenticated] = useState<boolean | null>(null);
  const [key, setKey] = useState('');
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const [ssoEnabled, setSSOEnabled] = useState(false);

  useEffect(() => {
    const controller = new AbortController();
    const expired = () => {
      setCSRFToken('');
      setAuthenticated(false);
    };
    window.addEventListener('orchestrator:session-expired', expired);
    api.get<Session>('/session', { signal: controller.signal }).then(({ data }) => {
      if (controller.signal.aborted) return;
      setCSRFToken(data.csrfToken);
      setSSOEnabled(data.ssoEnabled);
      setAuthenticated(data.authenticated);
    }).catch((err: unknown) => {
      if (controller.signal.aborted) return;
      setError(err instanceof Error ? err.message : 'Unable to reach the server');
      setAuthenticated(false);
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
      const { data } = await api.post<Session>('/session', { apiKey: key });
      setCSRFToken(data.csrfToken);
      setKey('');
      setAuthenticated(data.authenticated);
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Sign-in failed');
    } finally {
      setBusy(false);
    }
  }

  if (authenticated) return children;
  if (authenticated === null) return <main className="p-6 text-sm" role="status">Connecting to Orchestrator…</main>;

  return (
    <main className="min-h-screen grid place-items-center bg-background p-6">
      <form onSubmit={signIn} className="w-full max-w-sm space-y-4 rounded-lg border border-border bg-card p-6">
        <h1 className="text-lg font-semibold">Sign in to Orchestrator</h1>
        {ssoEnabled && <a className="block underline" href="/api/v1/sso/start">Sign in with SSO</a>}
        <label className="block space-y-1 text-sm">
          <span>API key</span>
          <input
            type="password"
            value={key}
            onChange={(event) => setKey(event.target.value)}
            required
            autoComplete="current-password"
            className="w-full rounded border border-border bg-background px-3 py-2"
          />
        </label>
        {error && <p role="alert" className="text-sm text-red-600">{error}</p>}
        <button type="submit" disabled={busy} className="rounded bg-primary px-3 py-2 text-sm text-primary-foreground">
          {busy ? 'Signing in…' : 'Sign in'}
        </button>
      </form>
    </main>
  );
}
