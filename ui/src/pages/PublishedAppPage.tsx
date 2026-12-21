import { useCallback, useEffect, useState, type FormEvent } from 'react';
import { useParams } from 'react-router-dom';
import { Download, Loader2, Lock, Send, FileText, AlertCircle } from 'lucide-react';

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

const fieldClass = 'w-full rounded-md border border-border bg-background px-3 py-2 text-sm focus:outline-none focus:ring-1 focus:ring-primary';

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
      <div className="min-h-screen bg-muted/20 flex items-center justify-center p-6">
        <form onSubmit={submitToken} className="w-full max-w-sm rounded-xl border border-border bg-card p-6 shadow-sm space-y-4">
          <div className="flex items-center gap-2 font-semibold text-base text-foreground">
            <Lock size={18} className="text-primary" /> Open app: {slug}
          </div>
          <p className="text-xs text-muted-foreground">
            Enter your scoped app access key. This key only grants access to this published app view.
          </p>
          {error && (
            <div role="alert" className="rounded border border-red-500/30 bg-red-500/10 px-3 py-2 text-xs text-red-600 flex items-center gap-1.5">
              <AlertCircle size={13} /> {error}
            </div>
          )}
          <label className="block space-y-1 text-xs">
            <span className="font-medium">App access key</span>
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
          <button type="submit" className="w-full rounded-md bg-primary px-4 py-2 text-sm font-medium text-primary-foreground hover:opacity-90">
            Continue
          </button>
        </form>
      </div>
    );
  }

  if (!meta) {
    return (
      <div className="min-h-screen bg-muted/20 flex items-center justify-center p-6">
        <Loader2 className="animate-spin text-primary" size={24} />
      </div>
    );
  }

  const inputEntries = Object.entries(meta.allowedInputs ?? {});
  const pct = activeRun && activeRun.progress.total > 0
    ? Math.round((activeRun.progress.completed / activeRun.progress.total) * 100)
    : 0;

  return (
    <div className="min-h-screen bg-muted/20 p-6">
      <div className="max-w-3xl mx-auto space-y-5">
        <header className="rounded-xl border border-border bg-card p-5 flex items-start justify-between gap-4">
          <div>
            <h1 className="text-xl font-bold text-foreground">{meta.title}</h1>
            {meta.description && <p className="text-sm text-muted-foreground mt-1">{meta.description}</p>}
            <p className="text-[11px] text-muted-foreground mt-2 uppercase tracking-wider font-semibold">
              {meta.mode} view · release v{meta.releaseVersion} · pinned template {meta.templateId}@v{meta.templateVersion}
            </p>
          </div>
          <button type="button" onClick={signOut} className="rounded border border-border px-3 py-1 text-xs hover:bg-secondary">
            Sign out
          </button>
        </header>

        {error && (
          <div role="alert" className="rounded-lg border border-red-500/30 bg-red-500/10 px-4 py-2.5 text-xs text-red-600 flex items-center gap-2">
            <AlertCircle size={14} /> {error}
          </div>
        )}

        <form onSubmit={submitRun} className="rounded-xl border border-border bg-card p-5 space-y-4">
          {inputEntries.map(([key, spec]) => (
            <label key={key} className="block space-y-1 text-sm">
              <span className="font-medium text-xs">
                {key} {spec.required && <span className="text-red-500">*</span>}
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
            <label className="block space-y-1 text-sm">
              <span className="font-medium text-xs">Message</span>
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

          <button type="submit" disabled={busy} className="inline-flex items-center gap-1.5 rounded-md bg-primary px-4 py-2 text-sm font-medium text-primary-foreground hover:opacity-90 disabled:opacity-50">
            {busy ? <Loader2 size={14} className="animate-spin" /> : meta.mode === 'chat' ? <Send size={14} /> : <FileText size={14} />}
            {meta.mode === 'chat' ? 'Send' : meta.mode === 'report' ? 'Generate report' : 'Submit'}
          </button>
        </form>

        {activeRun && (
          <section className="rounded-xl border border-border bg-card p-5 space-y-4">
            <div className="flex items-center justify-between text-sm">
              <span className="font-semibold">Run {activeRun.status}</span>
              <span className="text-xs text-muted-foreground">
                {activeRun.progress.completed}/{activeRun.progress.total} steps complete ({pct}%)
              </span>
            </div>
            <div className="h-2 rounded-full bg-secondary overflow-hidden">
              <div className="h-full bg-primary transition-all" style={{ width: `${pct}%` }} />
            </div>
            {activeRun.message && <p className="text-xs text-red-600">{activeRun.message}</p>}
            {activeRun.outputs.length > 0 && (
              <div className="space-y-3">
                {activeRun.outputs.map((out) => (
                  <div key={out.artifactId} className="rounded-lg border border-border bg-muted/20 p-3 space-y-1">
                    <div className="text-xs font-semibold text-foreground">{out.name}</div>
                    <pre className="text-xs whitespace-pre-wrap break-words font-sans text-foreground">{renderOutputData(out.data)}</pre>
                  </div>
                ))}
              </div>
            )}
            {(activeRun.artifacts.length > 0 || activeRun.files.length > 0) && (
              <div className="flex flex-wrap gap-2 pt-2 border-t border-border">
                {activeRun.artifacts.map((art) => (
                  <button
                    key={art.id}
                    type="button"
                    onClick={() => void downloadProtected(art.downloadUrl, `${art.name}.json`)}
                    className="inline-flex items-center gap-1.5 rounded border border-border px-3 py-1.5 text-xs hover:bg-secondary"
                  >
                    <Download size={12} /> {art.name}
                  </button>
                ))}
                {activeRun.files.map((file) => (
                  <button
                    key={`${file.id}@${file.version}`}
                    type="button"
                    onClick={() => void downloadProtected(file.downloadUrl, file.name)}
                    className="inline-flex items-center gap-1.5 rounded border border-primary/40 bg-primary/10 px-3 py-1.5 text-xs text-primary"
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
            <h2 className="text-xs font-semibold uppercase tracking-wider text-muted-foreground">Recent runs</h2>
            <ul className="divide-y divide-border text-xs">
              {runs.map((r) => (
                <li key={r.runId} className="py-2 flex items-center justify-between gap-2">
                  <span>{r.status} · {r.progress.completed}/{r.progress.total} steps · {new Date(r.createdAt).toLocaleString()}</span>
                  <button type="button" onClick={() => void loadRunDetail(r.runId)} className="text-primary hover:underline">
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

