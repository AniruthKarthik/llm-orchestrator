import { useCallback, useEffect, useRef, useState, type FormEvent } from 'react';
import { useParams } from 'react-router-dom';
import { Download, Loader2, Lock, Send, FileText, Sun, Moon, RefreshCw, AlertCircle } from 'lucide-react';
import { useTheme } from '@/hooks/useTheme';
import { StatusBadge, ErrorAlert } from '@/components/ui/primitives';
import { PublishedOutput } from '@/components/PublishedOutput';
import { publishedDownloadPath } from '@/lib/publishedOutput';

interface FieldSpec {
  type: string;
  required?: boolean;
  description?: string;
}

interface AppMeta {
  slug: string;
  title: string;
  description?: string;
  mode: 'form' | 'chat' | 'report';
  releaseVersion: number;
  templateId: string;
  templateVersion: number;
  allowedInputs?: Record<string, FieldSpec>;
  allowedOutputs?: string[];
  allowArtifacts: boolean;
  allowFiles: boolean;
}

interface AppRunProgress {
  total: number;
  completed: number;
  failed: number;
  running: number;
  waitingApproval: number;
}

interface AppRunSummary {
  runId: string;
  releaseVersion: number;
  status: string;
  createdAt: string;
  progress: AppRunProgress;
}

interface AppRunDetail {
  runId: string;
  releaseVersion: number;
  status: string;
  message?: string;
  progress: AppRunProgress;
  outputs: Array<{ artifactId: string; name: string; type: string; data: unknown }>;
  artifacts: Array<{ id: string; name: string; type: string }>;
  files: Array<{ id: string; version: number; name: string; mediaType: string }>;
}

type AppPhase = 'no-key' | 'loading' | 'ready' | 'denied' | 'error';

const fieldClass = 'w-full rounded-md border border-input bg-background px-3 py-2 text-sm text-foreground placeholder:text-muted-foreground focus:outline-none focus:border-primary focus:ring-2 focus:ring-primary/20 transition-colors';

function errorMessage(err: unknown, fallback: string): string {
  if (err instanceof Error && err.message) return err.message;
  return fallback;
}

export default function PublishedAppPage() {
  const { slug = '' } = useParams();
  return <PublishedAppInner key={slug} slug={slug} />;
}

function PublishedAppInner({ slug }: { slug: string }) {
  const { theme, toggleTheme } = useTheme();
  const storageKey = `orch_app_token:${slug}`;
  const [tokenInput, setTokenInput] = useState('');
  const [token, setToken] = useState(() => sessionStorage.getItem(storageKey) ?? '');
  const [phase, setPhase] = useState<AppPhase>(() => (sessionStorage.getItem(storageKey) ? 'loading' : 'no-key'));
  const [meta, setMeta] = useState<AppMeta | null>(null);
  const [runs, setRuns] = useState<AppRunSummary[]>([]);
  const [activeRun, setActiveRun] = useState<AppRunDetail | null>(null);
  const [pendingRunId, setPendingRunId] = useState<string | null>(null);
  const [formValues, setFormValues] = useState<Record<string, string | boolean>>({});
  const [chatMessage, setChatMessage] = useState('');
  const [error, setError] = useState('');
  const [runsError, setRunsError] = useState('');
  const [busy, setBusy] = useState(false);

  const metaAbortRef = useRef<AbortController | null>(null);
  const detailAbortRef = useRef<AbortController | null>(null);

  const authFetch = useCallback(
    async (path: string, init?: RequestInit) => {
      const headers = new Headers(init?.headers);
      headers.set('Authorization', `Bearer ${token}`);
      if (init?.body && !headers.has('Content-Type')) {
        headers.set('Content-Type', 'application/json');
      }
      return fetch(path, { ...init, headers, mode: 'same-origin', redirect: 'error' });
    },
    [token],
  );

  const loadMetaAndRuns = useCallback(async (signal?: AbortSignal) => {
    if (!token || !slug) return;
    try {
      const mRes = await authFetch(`/api/v1/apps/${encodeURIComponent(slug)}`, { signal });
      if (signal?.aborted) return;
      if (mRes.status === 401 || mRes.status === 403) {
        const body = await mRes.json().catch(() => ({ error: 'Access denied' }));
        if (signal?.aborted) return;
        setMeta(null);
        setRuns([]);
        setActiveRun(null);
        setPhase('denied');
        setError(body.error || 'Access denied. Your key may be invalid or revoked.');
        return;
      }
      if (!mRes.ok) {
        const body = await mRes.json().catch(() => ({ error: 'Unable to load app.' }));
        if (signal?.aborted) return;
        setError(body.error || `Unable to load app (HTTP ${mRes.status}).`);
        setPhase((cur) => (cur === 'ready' ? 'ready' : 'error'));
        return;
      }
      const m = (await mRes.json()) as AppMeta;
      if (signal?.aborted) return;
      setMeta(m);
      setPhase('ready');
      setError('');

      try {
        const rRes = await authFetch(`/api/v1/apps/${encodeURIComponent(slug)}/runs`, { signal });
        if (signal?.aborted) return;
        if (rRes.status === 401 || rRes.status === 403) {
          const body = await rRes.json().catch(() => ({ error: 'Access denied' }));
          setPhase('denied');
          setError(body.error || 'Access denied.');
          return;
        }
        if (rRes.ok) {
          const list = (await rRes.json()) as AppRunSummary[];
          setRuns(Array.isArray(list) ? list : []);
          setRunsError('');
        } else {
          setRunsError(`Could not refresh recent runs (HTTP ${rRes.status}).`);
        }
      } catch (err) {
        if (!signal?.aborted) setRunsError(errorMessage(err, 'Could not refresh recent runs.'));
      }
    } catch (err) {
      if (signal?.aborted) return;
      setError(errorMessage(err, 'Network error while reaching the app server.'));
      setPhase((cur) => (cur === 'ready' ? 'ready' : 'error'));
    }
  }, [authFetch, slug, token]);

  useEffect(() => {
    if (!token) return;
    metaAbortRef.current?.abort();
    const controller = new AbortController();
    metaAbortRef.current = controller;
    queueMicrotask(() => void loadMetaAndRuns(controller.signal));
    return () => controller.abort();
  }, [token, loadMetaAndRuns]);

  const loadRunDetail = useCallback(
    async (runId: string) => {
      detailAbortRef.current?.abort();
      const controller = new AbortController();
      detailAbortRef.current = controller;
      try {
        const res = await authFetch(
          `/api/v1/apps/${encodeURIComponent(slug)}/runs/${encodeURIComponent(runId)}`,
          { signal: controller.signal },
        );
        if (controller.signal.aborted) return;
        if (res.status === 401 || res.status === 403) {
          const body = await res.json().catch(() => ({ error: 'Access denied' }));
          setPhase('denied');
          setError(body.error || 'Access denied.');
          return;
        }
        if (!res.ok) {
          const body = await res.json().catch(() => ({ error: 'Unable to load run.' }));
          setPendingRunId(runId);
          setError(body.error || `Unable to load run (HTTP ${res.status}).`);
          return;
        }
        const detail = (await res.json()) as AppRunDetail;
        if (controller.signal.aborted) return;
        if (detail.runId !== runId) throw new Error('The server returned a different run.');
        setActiveRun(detail);
        setPendingRunId(null);
        setError('');
        return detail;
      } catch (err) {
        if (controller.signal.aborted) return;
        setPendingRunId(runId);
        setError(errorMessage(err, 'Network error while loading run status.'));
        return undefined;
      }
    },
    [authFetch, slug],
  );

  useEffect(() => {
    if (phase !== 'ready' || !activeRun || !['QUEUED', 'RUNNING'].includes(activeRun.status)) return;
    const timer = setTimeout(() => {
      void loadRunDetail(activeRun.runId);
      void loadMetaAndRuns();
    }, 1_500);
    return () => clearTimeout(timer);
  }, [phase, activeRun, loadMetaAndRuns, loadRunDetail]);

  useEffect(() => {
    return () => {
      metaAbortRef.current?.abort();
      detailAbortRef.current?.abort();
    };
  }, []);

  const submitToken = (e: FormEvent) => {
    e.preventDefault();
    const cleaned = tokenInput.trim();
    if (!cleaned) return;
    sessionStorage.setItem(storageKey, cleaned);
    setMeta(null);
    setRuns([]);
    setActiveRun(null);
    setPendingRunId(null);
    setFormValues({});
    setChatMessage('');
    setError('');
    setRunsError('');
    setPhase('loading');
    setToken(cleaned);
    setTokenInput('');
  };

  const signOut = () => {
    metaAbortRef.current?.abort();
    detailAbortRef.current?.abort();
    sessionStorage.removeItem(storageKey);
    setToken('');
    setMeta(null);
    setRuns([]);
    setActiveRun(null);
    setPendingRunId(null);
    setFormValues({});
    setChatMessage('');
    setError('');
    setRunsError('');
    setPhase('no-key');
  };

  const retryLoad = () => {
    setError('');
    if (!meta) setPhase('loading');
    void loadMetaAndRuns();
    if (pendingRunId) void loadRunDetail(pendingRunId);
  };

  const submitRun = async (e: FormEvent) => {
    e.preventDefault();
    if (!meta) return;
    setBusy(true);
    setError('');
    try {
      const inputs: Record<string, unknown> = {};
      for (const [key, spec] of Object.entries(meta.allowedInputs ?? {})) {
        const raw = formValues[key];
        if (spec.type === 'bool') {
          inputs[key] = Boolean(raw);
        } else if (raw !== undefined && String(raw).trim() !== '') {
          if (spec.type === 'int') inputs[key] = parseInt(String(raw), 10);
          else if (spec.type === 'number') inputs[key] = Number(raw);
          else inputs[key] = String(raw);
        }
      }
      const payload: Record<string, unknown> = { inputs };
      if (meta.mode === 'chat') payload.goal = chatMessage.trim();
      const res = await authFetch(`/api/v1/apps/${encodeURIComponent(slug)}/runs`, {
        method: 'POST',
        body: JSON.stringify(payload),
      });
      const body = await res.json().catch(() => ({}));
      if (res.status === 401 || res.status === 403) {
        setPhase('denied');
        setError(body.error || 'Access denied.');
        return;
      }
      if (!res.ok) {
        setError(body.error || `Submission failed (HTTP ${res.status}).`);
        return;
      }
      if (meta.mode === 'chat') setChatMessage('');
      if (body.runId) {
        setPendingRunId(String(body.runId));
        await loadRunDetail(String(body.runId));
      }
      await loadMetaAndRuns();
    } catch (err) {
      setError(errorMessage(err, 'Network error while submitting request.'));
    } finally {
      setBusy(false);
    }
  };

  const downloadProtected = async (url: string | null, filename: string) => {
    if (!url) {
      setError('Download is unavailable for this run.');
      return;
    }
    setError('');
    try {
      const res = await authFetch(url);
      if (res.status === 401 || res.status === 403) {
        const body = await res.json().catch(() => ({ error: 'Download denied.' }));
        setError(body.error || 'Download denied.');
        return;
      }
      if (!res.ok) {
        const body = await res.json().catch(() => ({ error: 'Download failed.' }));
        setError(body.error || `Download failed (HTTP ${res.status}).`);
        return;
      }
      const blob = await res.blob();
      const objUrl = URL.createObjectURL(blob);
      const a = document.createElement('a');
      a.href = objUrl;
      a.download = filename;
      document.body.appendChild(a);
      a.click();
      document.body.removeChild(a);
      setTimeout(() => URL.revokeObjectURL(objUrl), 1000);
    } catch (err) {
      setError(errorMessage(err, 'Network error while downloading file.'));
    }
  };

  const themeToggleBtn = (
    <button
      type="button"
      onClick={toggleTheme}
      aria-label={theme === 'light' ? 'Switch to dark mode' : 'Switch to light mode'}
      className="inline-flex items-center gap-1.5 h-8 px-2.5 rounded-md border border-border bg-card text-xs font-medium text-muted-foreground hover:text-foreground hover:bg-secondary transition-colors"
    >
      {theme === 'light' ? <Moon size={14} /> : <Sun size={14} />}
      <span className="hidden sm:inline">{theme === 'light' ? 'Dark' : 'Light'}</span>
    </button>
  );

  if (phase === 'no-key' || phase === 'denied') {
    return (
      <div className="min-h-screen relative bg-background flex items-center justify-center p-6">
        <div className="absolute top-5 right-5">{themeToggleBtn}</div>

        <form onSubmit={submitToken} className="w-full max-w-sm rounded-xl border border-border bg-card p-6 shadow-sm space-y-4">
          <div className="flex items-center gap-2 font-semibold text-base text-foreground">
            <div className="w-8 h-8 rounded-lg bg-accent border border-border flex items-center justify-center text-primary">
              <Lock size={15} />
            </div>
            <h1 className="font-display text-lg font-medium">Open app: {slug}</h1>
          </div>
          <p className="text-xs text-muted-foreground leading-relaxed">
            Enter your scoped app access key. This key only grants access to this published view.
          </p>
          {error && <ErrorAlert message={error} />}
          <label className="block space-y-1.5 text-xs">
            <span className="font-medium text-foreground">App access key</span>
            <input
              type="password"
              required
              autoComplete="off"
              value={tokenInput}
              onChange={(e) => setTokenInput(e.target.value)}
              placeholder="app_..."
              className={fieldClass}
            />
          </label>
          <button type="submit" className="w-full h-9 rounded-md bg-primary px-4 text-sm font-medium text-primary-foreground hover:bg-primary-hover transition-colors">
            Continue
          </button>
          {phase === 'denied' && (
            <button type="button" onClick={signOut} className="w-full text-xs text-muted-foreground hover:text-foreground underline">
              Clear stored key
            </button>
          )}
        </form>
      </div>
    );
  }

  if (phase === 'error' && !meta) {
    return (
      <div className="min-h-screen relative bg-background flex items-center justify-center p-6">
        <div className="absolute top-5 right-5">{themeToggleBtn}</div>
        <div className="w-full max-w-md rounded-xl border border-border bg-card p-6 shadow-sm space-y-4">
          <div className="flex items-center gap-2.5 text-danger-text">
            <AlertCircle size={18} />
            <h1 className="font-display text-xl font-medium text-foreground">Unable to open {slug}</h1>
          </div>
          <ErrorAlert message={error || 'The app could not be reached.'} />
          <div className="flex flex-wrap gap-2">
            <button
              type="button"
              onClick={retryLoad}
              className="inline-flex items-center gap-1.5 h-9 px-4 rounded-md bg-primary text-primary-foreground text-xs font-medium hover:bg-primary-hover transition-colors"
            >
              <RefreshCw size={13} /> Retry
            </button>
            <button
              type="button"
              onClick={signOut}
              className="inline-flex items-center gap-1.5 h-9 px-4 rounded-md border border-border bg-card text-foreground text-xs font-medium hover:bg-secondary transition-colors"
            >
              Change key
            </button>
          </div>
        </div>
      </div>
    );
  }

  if (phase === 'loading' || !meta) {
    return (
      <div className="min-h-screen bg-background flex flex-col items-center justify-center gap-3 p-6" role="status">
        <Loader2 className="animate-spin text-primary" size={24} />
        <span className="text-xs text-muted-foreground">Loading {slug}…</span>
      </div>
    );
  }

  const inputEntries = Object.entries(meta.allowedInputs ?? {});
  const pct = activeRun && activeRun.progress.total > 0
    ? Math.round((activeRun.progress.completed / activeRun.progress.total) * 100)
    : 0;

  return (
    <div className="min-h-screen bg-background p-4 sm:p-6">
      <div className="max-w-3xl mx-auto space-y-5">
        <header className="rounded-xl border border-border bg-card p-5 flex flex-wrap items-start justify-between gap-4">
          <div className="min-w-0">
            <h1 className="font-display text-2xl font-medium tracking-tight text-foreground">{meta.title}</h1>
            {meta.description && <p className="text-sm text-muted-foreground mt-1">{meta.description}</p>}
            <p className="font-mono text-[10.5px] text-muted-foreground mt-2 uppercase tracking-[0.12em]">
              {meta.mode} view · release v{meta.releaseVersion} · pinned {meta.templateId}@v{meta.templateVersion}
            </p>
            <p className="text-[11px] text-muted-foreground mt-1">
              Artifacts: {meta.allowArtifacts ? 'enabled' : 'disabled'} · Files: {meta.allowFiles ? 'enabled' : 'disabled'}
            </p>
          </div>
          <div className="flex items-center gap-2 shrink-0">
            {themeToggleBtn}
            <button type="button" onClick={signOut} className="rounded-md border border-border bg-card px-3 h-8 text-xs font-medium hover:bg-secondary transition-colors">
              Sign out
            </button>
          </div>
        </header>

        {error && (
          <ErrorAlert
            message={error}
            onRetry={pendingRunId ? () => void loadRunDetail(pendingRunId) : retryLoad}
          />
        )}
        {pendingRunId && !activeRun && (
          <div role="status" className="rounded-lg border border-warning-border bg-warning-bg px-4 py-3 text-xs text-warning-text flex flex-wrap items-center justify-between gap-2">
            <span>Submission accepted (run <span className="font-mono">{pendingRunId}</span>). Loading its status failed.</span>
            <button type="button" onClick={() => void loadRunDetail(pendingRunId)} className="font-semibold underline">
              Reopen run
            </button>
          </div>
        )}

        <form onSubmit={submitRun} className="rounded-xl border border-border bg-card p-5 space-y-4">
          {inputEntries.map(([key, spec]) => (
            <label key={key} className="block space-y-1.5 text-sm">
              <span className="font-medium text-xs text-foreground">
                {key} {spec.required && <span className="text-danger-text">*</span>}
                {spec.description && <span className="text-muted-foreground font-normal"> — {spec.description}</span>}
              </span>
              {spec.type === 'bool' ? (
                <input
                  type="checkbox"
                  checked={Boolean(formValues[key])}
                  onChange={(e) => setFormValues((prev) => ({ ...prev, [key]: e.target.checked }))}
                  className="block h-4 w-4 accent-primary"
                />
              ) : (
                <input
                  type={spec.type === 'int' || spec.type === 'number' ? 'number' : 'text'}
                  required={Boolean(spec.required)}
                  value={String(formValues[key] ?? '')}
                  onChange={(e) => setFormValues((prev) => ({ ...prev, [key]: e.target.value }))}
                  className={fieldClass}
                />
              )}
            </label>
          ))}

          {meta.mode === 'chat' && (
            <label className="block space-y-1.5 text-sm">
              <span className="font-medium text-xs text-foreground">Message</span>
              <textarea
                required
                rows={3}
                value={chatMessage}
                onChange={(e) => setChatMessage(e.target.value)}
                placeholder="Ask a question or request an update…"
                className={fieldClass}
              />
            </label>
          )}

          <button type="submit" disabled={busy} className="inline-flex items-center gap-1.5 h-9 rounded-md bg-primary px-4 text-sm font-medium text-primary-foreground hover:bg-primary-hover transition-colors disabled:opacity-50">
            {busy ? <Loader2 size={14} className="animate-spin" /> : meta.mode === 'chat' ? <Send size={14} /> : <FileText size={14} />}
            {meta.mode === 'chat' ? 'Send' : meta.mode === 'report' ? 'Generate report' : 'Submit'}
          </button>
        </form>

        {activeRun && (
          <section className="rounded-xl border border-border bg-card p-5 space-y-4">
            <div className="flex flex-wrap items-center justify-between gap-2 text-sm">
              <div className="flex items-center gap-2">
                <h2 className="font-semibold text-foreground">Run results<span className="sr-only"> Run {activeRun.status}</span></h2>
                <StatusBadge status={activeRun.status} />
              </div>
              <span className="text-xs text-muted-foreground tabular-nums">
                {activeRun.progress.completed}/{activeRun.progress.total} steps complete ({pct}%)
              </span>
            </div>
            <div className="h-2 rounded-full bg-secondary overflow-hidden">
              <div className="h-full bg-primary transition-all" style={{ width: `${pct}%` }} />
            </div>
            {activeRun.message && <p className="text-xs text-danger-text">{activeRun.message}</p>}
            {activeRun.outputs.length > 0 && (
              <div className="space-y-3">
                {activeRun.outputs.map((out) => (
                  <PublishedOutput key={out.artifactId} name={out.name} type={out.type} data={out.data} reportMode={meta.mode === 'report'} />
                ))}
              </div>
            )}
            {(activeRun.artifacts.length > 0 || activeRun.files.length > 0) && (
              <div className="flex flex-wrap gap-2 pt-3 border-t border-border">
                {activeRun.artifacts.map((art) => (
                  <button
                    key={art.id}
                    type="button"
                    onClick={() => void downloadProtected(
                      publishedDownloadPath(slug, activeRun.runId, { kind: 'artifact', id: art.id }),
                      art.name.toLowerCase().endsWith('.json') ? art.name : art.name + '.json',
                    )}
                    className="inline-flex items-center gap-1.5 rounded-md border border-border bg-card px-3 py-1.5 text-xs font-medium hover:bg-secondary transition-colors"
                  >
                    <Download size={12} /> {art.name}
                  </button>
                ))}
                {activeRun.files.map((file) => (
                  <button
                    key={`${file.id}@${file.version}`}
                    type="button"
                    onClick={() => void downloadProtected(
                      publishedDownloadPath(slug, activeRun.runId, { kind: 'file', id: file.id, version: file.version }),
                      file.name,
                    )}
                    className="inline-flex items-center gap-1.5 rounded-md border border-primary/40 bg-primary-soft px-3 py-1.5 text-xs font-medium text-primary hover:opacity-90"
                  >
                    <Download size={12} /> {file.name}
                  </button>
                ))}
              </div>
            )}
          </section>
        )}

        {(runs.length > 0 || runsError) && (
          <section className="rounded-xl border border-border bg-card p-4 space-y-2">
            <h2 className="text-[11px] font-semibold uppercase tracking-wider text-muted-foreground">Recent runs</h2>
            {runsError && <p role="alert" className="text-xs text-warning-text">{runsError}</p>}
            <ul className="divide-y divide-border text-xs">
              {runs.map((r) => (
                <li key={r.runId} className="py-2.5 flex items-center justify-between gap-2">
                  <div className="flex flex-wrap items-center gap-2">
                    <StatusBadge status={r.status} />
                    <span className="text-muted-foreground tabular-nums">
                      {r.progress.completed}/{r.progress.total} steps · {new Date(r.createdAt).toLocaleString()}
                    </span>
                  </div>
                  <button type="button" onClick={() => void loadRunDetail(r.runId)} className="text-primary font-medium hover:underline">
                    View
                  </button>
                </li>
              ))}
            </ul>
          </section>
        )}
      </div>
    </div>
  );
}
