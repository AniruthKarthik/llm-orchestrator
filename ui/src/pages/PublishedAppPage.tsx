import { useCallback, useEffect, useState, type FormEvent } from 'react';
import { useParams } from 'react-router-dom';
import { Download, Loader2, Lock, Send, FileText, Sun, Moon } from 'lucide-react';
import { useTheme } from '@/hooks/useTheme';
import { StatusBadge, ErrorAlert } from '@/components/ui/primitives';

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
  artifacts: Array<{ id: string; name: string; type: string; downloadUrl: string }>;
  files: Array<{ id: string; version: number; name: string; mediaType: string; downloadUrl: string }>;
}

const fieldClass = 'w-full rounded-md border border-input bg-background px-3 py-2 text-sm text-foreground placeholder:text-muted-foreground focus:outline-none focus:border-primary focus:ring-2 focus:ring-primary/20 transition-colors';

function renderOutputData(data: unknown): string {
  if (typeof data === 'string') return data;
  if (data && typeof data === 'object' && !Array.isArray(data)) {
    const obj = data as Record<string, unknown>;
    if (typeof obj.response === 'string') return obj.response;
    if (typeof obj.output === 'string') return obj.output;
  }
  return JSON.stringify(data, null, 2);
}

export default function PublishedAppPage() {
  const { slug = '' } = useParams();
  const { theme, toggleTheme } = useTheme();
  const storageKey = `orch_app_token:${slug}`;
  const [tokenInput, setTokenInput] = useState('');
  const [token, setToken] = useState(() => sessionStorage.getItem(storageKey) ?? '');
  const [meta, setMeta] = useState<AppMeta | null>(null);
  const [runs, setRuns] = useState<AppRunSummary[]>([]);
  const [activeRun, setActiveRun] = useState<AppRunDetail | null>(null);
  const [formValues, setFormValues] = useState<Record<string, string | boolean>>({});
  const [chatMessage, setChatMessage] = useState('');
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);

  const authFetch = useCallback(
    async (path: string, init?: RequestInit) => {
      const headers = new Headers(init?.headers);
      headers.set('Authorization', `Bearer ${token}`);
      if (init?.body && !headers.has('Content-Type')) {
        headers.set('Content-Type', 'application/json');
      }
      return fetch(path, { ...init, headers });
    },
    [token]
  );

  const loadMetaAndRuns = useCallback(async () => {
    if (!token || !slug) return;
    setError('');
    const [mRes, rRes] = await Promise.all([
      authFetch(`/api/v1/apps/${encodeURIComponent(slug)}`),
      authFetch(`/api/v1/apps/${encodeURIComponent(slug)}/runs`),
    ]);
    if (mRes.status === 401 || mRes.status === 403) {
      const body = await mRes.json().catch(() => ({ error: 'Access denied' }));
      setMeta(null);
      setError(body.error || 'Access denied');
      return;
    }
    if (!mRes.ok) {
      setError('Unable to load app.');
      return;
    }
    const m = (await mRes.json()) as AppMeta;
    setMeta(m);
    if (rRes.ok) {
      const list = (await rRes.json()) as AppRunSummary[];
      setRuns(Array.isArray(list) ? list : []);
    }
  }, [authFetch, slug, token]);

  useEffect(() => {
    queueMicrotask(() => void loadMetaAndRuns());
  }, [loadMetaAndRuns]);

  const loadRunDetail = useCallback(
    async (runId: string) => {
      const res = await authFetch(`/api/v1/apps/${encodeURIComponent(slug)}/runs/${encodeURIComponent(runId)}`);
      if (!res.ok) {
        const body = await res.json().catch(() => ({ error: 'Unable to load run.' }));
        setError(body.error || 'Unable to load run.');
        return;
      }
      const detail = (await res.json()) as AppRunDetail;
      setActiveRun(detail);
      return detail;
    },
    [authFetch, slug]
  );

  useEffect(() => {
    if (!activeRun || !['QUEUED', 'RUNNING'].includes(activeRun.status)) return;
    const timer = setTimeout(() => {
      void loadRunDetail(activeRun.runId);
      void loadMetaAndRuns();
    }, 1_500);
    return () => clearTimeout(timer);
  }, [activeRun, loadMetaAndRuns, loadRunDetail]);

  const submitToken = (e: FormEvent) => {
    e.preventDefault();
    const cleaned = tokenInput.trim();
    if (!cleaned) return;
    sessionStorage.setItem(storageKey, cleaned);
    setToken(cleaned);
    setTokenInput('');
  };

  const signOut = () => {
    sessionStorage.removeItem(storageKey);
    setToken('');
    setMeta(null);
    setRuns([]);
    setActiveRun(null);
    setError('');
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
      if (!res.ok) {
        setError(body.error || 'Submission failed.');
        return;
      }
      if (meta.mode === 'chat') setChatMessage('');
      await loadRunDetail(body.runId);
      await loadMetaAndRuns();
    } finally {
      setBusy(false);
    }
  };

  const downloadProtected = async (url: string, filename: string) => {
    setError('');
    const res = await authFetch(url);
    if (!res.ok) {
      const body = await res.json().catch(() => ({ error: 'Download denied.' }));
      setError(body.error || 'Download denied.');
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
  };

  if (!token || (!meta && error)) {
    return (
      <div className="min-h-screen relative bg-background flex items-center justify-center p-6">
        <button
          type="button"
          onClick={toggleTheme}
          aria-label={theme === 'light' ? 'Switch to dark mode' : 'Switch to light mode'}
          className="absolute top-5 right-5 inline-flex items-center gap-1.5 h-8 px-2.5 rounded-md border border-border bg-card text-xs font-medium text-muted-foreground hover:text-foreground hover:bg-secondary transition-colors"
        >
          {theme === 'light' ? <Moon size={14} /> : <Sun size={14} />}
          <span>{theme === 'light' ? 'Dark' : 'Light'}</span>
        </button>

        <form onSubmit={submitToken} className="w-full max-w-sm rounded-xl border border-border bg-card p-6 shadow-sm space-y-4">
          <div className="flex items-center gap-2 font-semibold text-base text-foreground">
            <div className="w-8 h-8 rounded-lg bg-accent border border-border flex items-center justify-center text-primary">
              <Lock size={15} />
            </div>
            <span className="font-display text-lg font-medium">Open app: {slug}</span>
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
        </form>
      </div>
    );
  }

  if (!meta) {
    return (
      <div className="min-h-screen bg-background flex items-center justify-center p-6">
        <Loader2 className="animate-spin text-primary" size={24} />
      </div>
    );
  }

  const inputEntries = Object.entries(meta.allowedInputs ?? {});
  const pct = activeRun && activeRun.progress.total > 0
    ? Math.round((activeRun.progress.completed / activeRun.progress.total) * 100)
    : 0;

  return (
    <div className="min-h-screen bg-background p-6">
      <div className="max-w-3xl mx-auto space-y-5">
        <header className="rounded-xl border border-border bg-card p-5 flex items-start justify-between gap-4">
          <div className="min-w-0">
            <h1 className="font-display text-2xl font-medium tracking-tight text-foreground">{meta.title}</h1>
            {meta.description && <p className="text-sm text-muted-foreground mt-1">{meta.description}</p>}
            <p className="font-mono text-[10px] text-muted-foreground mt-2 uppercase tracking-[0.12em]">
              {meta.mode} view · release v{meta.releaseVersion} · pinned {meta.templateId}@v{meta.templateVersion}
            </p>
          </div>
          <div className="flex items-center gap-2 shrink-0">
            <button
              type="button"
              onClick={toggleTheme}
              aria-label={theme === 'light' ? 'Switch to dark mode' : 'Switch to light mode'}
              className="p-1.5 rounded-md border border-border bg-card text-muted-foreground hover:text-foreground hover:bg-secondary transition-colors"
            >
              {theme === 'light' ? <Moon size={14} /> : <Sun size={14} />}
            </button>
            <button type="button" onClick={signOut} className="rounded-md border border-border bg-card px-3 py-1.5 text-xs font-medium hover:bg-secondary transition-colors">
              Sign out
            </button>
          </div>
        </header>

        {error && <ErrorAlert message={error} />}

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
                <span className="font-semibold text-foreground">Run {activeRun.status}</span>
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
                  <div key={out.artifactId} className="rounded-lg border border-border bg-muted/30 p-3.5 space-y-1.5">
                    <div className="text-xs font-semibold text-foreground">{out.name}</div>
                    <pre className="text-xs whitespace-pre-wrap break-words font-sans text-foreground leading-relaxed">{renderOutputData(out.data)}</pre>
                  </div>
                ))}
              </div>
            )}
            {(activeRun.artifacts.length > 0 || activeRun.files.length > 0) && (
              <div className="flex flex-wrap gap-2 pt-3 border-t border-border">
                {activeRun.artifacts.map((art) => (
                  <button
                    key={art.id}
                    type="button"
                    onClick={() => void downloadProtected(art.downloadUrl, `${art.name}.json`)}
                    className="inline-flex items-center gap-1.5 rounded-md border border-border bg-card px-3 py-1.5 text-xs font-medium hover:bg-secondary transition-colors"
                  >
                    <Download size={12} /> {art.name}
                  </button>
                ))}
                {activeRun.files.map((file) => (
                  <button
                    key={`${file.id}@${file.version}`}
                    type="button"
                    onClick={() => void downloadProtected(file.downloadUrl, file.name)}
                    className="inline-flex items-center gap-1.5 rounded-md border border-primary/40 bg-primary-soft px-3 py-1.5 text-xs font-medium text-primary hover:opacity-90"
                  >
                    <Download size={12} /> {file.name}
                  </button>
                ))}
              </div>
            )}
          </section>
        )}

        {runs.length > 0 && (
          <section className="rounded-xl border border-border bg-card p-4 space-y-2">
            <h2 className="text-[11px] font-semibold uppercase tracking-wider text-muted-foreground">Recent runs</h2>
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
