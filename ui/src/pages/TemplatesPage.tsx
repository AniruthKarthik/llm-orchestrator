import { useCallback, useEffect, useState, type FormEvent } from 'react';
import { Link } from 'react-router-dom';
import { Package, Download, Upload, RotateCcw, ArrowUpCircle, Pin, PinOff, CheckCircle2, AlertCircle, Play, Globe, Ban } from 'lucide-react';
import api from '@/api/client';

interface ConnectionReq {
  alias: string;
  provider: string;
  scopes: string[];
  grantType?: string;
}

interface FieldSpec {
  type: string;
  required?: boolean;
  description?: string;
}

interface TemplateVersion {
  id: string;
  version: number;
  status: string;
  checksum: string;
  createdBy?: string;
  createdAt: string;
  publishedAt?: string;
  spec: {
    id: string;
    name: string;
    description?: string;
    inputSchema?: Record<string, FieldSpec>;
    outputSchema?: Record<string, FieldSpec>;
    requiredConnections?: ConnectionReq[];
    workflow: { name: string; tasks: Array<{ id: string; name: string }> };
    agents?: Array<{ id: string; name: string }>;
    skills?: Array<{ id: string; name: string }>;
  };
}

interface TemplateHead {
  id: string;
  currentVersion: number;
  previousVersion?: number;
  updatedAt: string;
}

interface TemplateInstance {
  id: string;
  templateId: string;
  templateVersion: number;
  workflowId: string;
  pinned: boolean;
  connectionBindings?: Record<string, string>;
  updatedAt: string;
}

interface ConnectorOption {
  id: string;
  provider: string;
  computedStatus: string;
}

interface PublishedApp {
  slug: string;
  title: string;
  description?: string;
  mode: 'form' | 'chat' | 'report';
  templateId: string;
  activeVersion: number;
  previousVersion?: number;
  status: string;
}

const field = 'rounded-md border border-border bg-background px-3 py-1.5 text-sm';

export default function TemplatesPage() {
  const [heads, setHeads] = useState<TemplateHead[]>([]);
  const [versions, setVersions] = useState<TemplateVersion[]>([]);
  const [instances, setInstances] = useState<TemplateInstance[]>([]);
  const [connectors, setConnectors] = useState<ConnectorOption[]>([]);
  const [apps, setApps] = useState<PublishedApp[]>([]);
  const [appSlug, setAppSlug] = useState('');
  const [appTitle, setAppTitle] = useState('');
  const [appMode, setAppMode] = useState<'form' | 'chat' | 'report'>('form');
  const [appInstId, setAppInstId] = useState('');
  const [appOutputs, setAppOutputs] = useState('');
  const [issuedToken, setIssuedToken] = useState<{ slug: string; token: string } | null>(null);
  const [sessionRole, setSessionRole] = useState('');
  const [error, setError] = useState('');
  const [statusMsg, setStatusMsg] = useState('');
  const [busy, setBusy] = useState(false);

  const [instTarget, setInstTarget] = useState<TemplateVersion | null>(null);
  const [wfId, setWfId] = useState('');
  const [wfName, setWfName] = useState('');
  const [bindings, setBindings] = useState<Record<string, string>>({});
  const [pinned, setPinned] = useState(true);

  const load = useCallback(async () => {
    try {
      const [tplRes, instRes, connRes, appsRes, sessRes] = await Promise.all([
        api.get<{ heads: TemplateHead[]; versions: TemplateVersion[] }>('/templates'),
        api.get<TemplateInstance[]>('/template-instances'),
        api.get<ConnectorOption[]>('/connectors').catch(() => ({ data: [] })),
        api.get<PublishedApp[]>('/published-apps').catch(() => ({ data: [] })),
        api.get<{ role: string }>('/session'),
      ]);
      setHeads(Array.isArray(tplRes.data?.heads) ? tplRes.data.heads : []);
      setVersions(Array.isArray(tplRes.data?.versions) ? tplRes.data.versions : []);
      setInstances(Array.isArray(instRes.data) ? instRes.data : []);
      setConnectors(Array.isArray(connRes.data) ? connRes.data : []);
      setApps(Array.isArray(appsRes.data) ? appsRes.data : []);
      setSessionRole(sessRes.data?.role ?? '');
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Failed to load templates');
    }
  }, []);

  useEffect(() => {
    queueMicrotask(() => void load());
  }, [load]);

  const canAuthor = sessionRole === 'owner' || sessionRole === 'builder';
  const canInstantiate = sessionRole === 'owner' || sessionRole === 'builder' || sessionRole === 'operator';

  const runAction = async (fn: () => Promise<void>) => {
    setBusy(true);
    setError('');
    setStatusMsg('');
    try {
      await fn();
      await load();
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Template action failed');
    } finally {
      setBusy(false);
    }
  };

  const publish = (id: string, version: number) =>
    runAction(async () => {
      await api.post(`/templates/${encodeURIComponent(id)}/versions/${version}/publish`);
      setStatusMsg(`Published template ${id} version ${version}.`);
    });

  const rollback = (id: string, targetVersion = 0) =>
    runAction(async () => {
      const { data } = await api.post<TemplateHead>(`/templates/${encodeURIComponent(id)}/rollback`, { targetVersion });
      setStatusMsg(`Rolled back ${id} to version ${data.currentVersion}. Pinned instances were not changed.`);
    });

  const exportBundle = async (id: string, version: number) => {
    setError('');
    try {
      const { data } = await api.get(`/templates/${encodeURIComponent(id)}/versions/${version}/export`);
      const blob = new Blob([JSON.stringify(data, null, 2)], { type: 'application/json' });
      const url = URL.createObjectURL(blob);
      const a = document.createElement('a');
      a.href = url;
      a.download = `${id}-v${version}.template.json`;
      document.body.appendChild(a);
      a.click();
      document.body.removeChild(a);
      setTimeout(() => URL.revokeObjectURL(url), 1000);
      setStatusMsg(`Exported portable bundle ${id}-v${version}.template.json.`);
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Export failed');
    }
  };

  const importBundle = async (file: File) => {
    await runAction(async () => {
      const raw = await file.text();
      const parsed = JSON.parse(raw);
      const { data } = await api.post<TemplateVersion>('/templates/import', parsed);
      setStatusMsg(`Imported template ${data.id} version ${data.version}.`);
    });
  };

  const submitInstantiate = async (e: FormEvent) => {
    e.preventDefault();
    if (!instTarget) return;
    await runAction(async () => {
      const { data } = await api.post<{ instance: TemplateInstance; workflow: { id: string } }>(
        `/templates/${encodeURIComponent(instTarget.id)}/instantiate`,
        {
          version: instTarget.version,
          workflowId: wfId.trim() || undefined,
          workflowName: wfName.trim() || undefined,
          connectionBindings: bindings,
          pinned,
        }
      );
      setStatusMsg(`Instantiated workflow ${data.workflow.id} pinned to ${instTarget.id}@v${data.instance.templateVersion}.`);
      setInstTarget(null);
      setWfId('');
      setWfName('');
      setBindings({});
      setPinned(true);
    });
  };

  const togglePin = (inst: TemplateInstance) =>
    runAction(async () => {
      await api.post(`/template-instances/${encodeURIComponent(inst.id)}/pin`, { pinned: !inst.pinned });
      setStatusMsg(`${inst.workflowId} is now ${!inst.pinned ? 'pinned' : 'unpinned'}.`);
    });

  const upgradeInstance = (inst: TemplateInstance) =>
    runAction(async () => {
      const { data } = await api.post<{ instance: TemplateInstance }>(`/template-instances/${encodeURIComponent(inst.id)}/upgrade`, {
        targetVersion: 0,
      });
      setStatusMsg(`Upgraded ${inst.workflowId} to version ${data.instance.templateVersion}.`);
    });

  const publishApp = (e: FormEvent) => {
    e.preventDefault();
    void runAction(async () => {
      const allowedOutputs = appOutputs.split(',').map((s) => s.trim()).filter(Boolean);
      const { data } = await api.post<{ app: PublishedApp; appToken?: string }>('/published-apps', {
        slug: appSlug.trim(),
        title: appTitle.trim(),
        mode: appMode,
        templateInstanceId: appInstId,
        allowedOutputs: allowedOutputs.length > 0 ? allowedOutputs : undefined,
      });
      if (data.appToken) {
        setIssuedToken({ slug: data.app.slug, token: data.appToken });
      }
      setStatusMsg(`Published app "${data.app.slug}" release v${data.app.activeVersion}.`);
      setAppSlug('');
      setAppTitle('');
      setAppOutputs('');
    });
  };

  const rollbackApp = (slug: string) =>
    runAction(async () => {
      const { data } = await api.post<PublishedApp>(`/published-apps/${encodeURIComponent(slug)}/rollback`, { targetVersion: 0 });
      setStatusMsg(`Rolled back app "${slug}" to release v${data.activeVersion}.`);
    });

  const revokeApp = (slug: string) =>
    runAction(async () => {
      await api.post(`/published-apps/${encodeURIComponent(slug)}/revoke`);
      setStatusMsg(`Revoked app "${slug}". Its access key no longer works.`);
    });

  const grouped = new Map<string, TemplateVersion[]>();
  for (const v of versions) {
    const arr = grouped.get(v.id) ?? [];
    arr.push(v);
    grouped.set(v.id, arr);
  }
  const templateIds = Array.from(grouped.keys()).sort();

  return (
    <div className="p-6 max-w-[1600px] mx-auto space-y-6">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h1 className="text-xl font-bold text-foreground flex items-center gap-2">
            <Package size={20} className="text-primary" /> Reusable Templates
          </h1>
          <p className="text-sm text-muted-foreground">
            Publish versioned workflow/agent compositions, transfer bundles across workspaces, and manage pinned instances.
          </p>
        </div>
        {canAuthor && (
          <label className="inline-flex items-center gap-1.5 rounded-md border border-border bg-card px-3 py-1.5 text-xs font-medium hover:bg-secondary cursor-pointer">
            <Upload size={14} /> Import bundle
            <input
              type="file"
              accept=".json,application/json"
              className="sr-only"
              onChange={(e) => {
                const f = e.target.files?.[0];
                if (f) void importBundle(f);
                e.target.value = '';
              }}
            />
          </label>
        )}
      </div>

      {sessionRole && !canInstantiate && (
        <p role="note" className="rounded border border-border bg-muted/40 px-3 py-2 text-xs text-muted-foreground">
          Read-only view: publishing requires builder or owner; instantiating and upgrading require operator, builder, or owner.
        </p>
      )}
      {error && (
        <div role="alert" className="rounded border border-red-500/30 bg-red-500/10 px-3 py-2 text-xs text-red-600 flex items-center gap-2">
          <AlertCircle size={14} /> {error}
        </div>
      )}
      {statusMsg && (
        <div role="status" className="rounded border border-emerald-500/30 bg-emerald-500/10 px-3 py-2 text-xs text-emerald-700 dark:text-emerald-300 flex items-center gap-2">
          <CheckCircle2 size={14} /> {statusMsg}
        </div>
      )}

      {instTarget && (
        <form onSubmit={submitInstantiate} className="rounded-lg border border-primary/40 bg-card p-5 space-y-4">
          <div className="flex items-center justify-between">
            <h2 className="text-sm font-semibold">Instantiate {instTarget.spec.name} (v{instTarget.version})</h2>
            <button type="button" onClick={() => setInstTarget(null)} className="text-xs text-muted-foreground hover:text-foreground">Cancel</button>
          </div>
          <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
            <label className="space-y-1 text-xs">
              <span className="font-semibold block">New Workflow ID (optional)</span>
              <input value={wfId} onChange={(e) => setWfId(e.target.value)} placeholder="auto-generated" className={`${field} w-full`} />
            </label>
            <label className="space-y-1 text-xs">
              <span className="font-semibold block">Workflow Name</span>
              <input value={wfName} onChange={(e) => setWfName(e.target.value)} placeholder={instTarget.spec.workflow.name} className={`${field} w-full`} />
            </label>
          </div>
          {(instTarget.spec.requiredConnections ?? []).length > 0 && (
            <div className="space-y-2">
              <div className="text-xs font-semibold">Bind workspace connections</div>
              {(instTarget.spec.requiredConnections ?? []).map((req) => (
                <div key={req.alias} className="grid grid-cols-1 md:grid-cols-2 gap-2 items-center text-xs">
                  <span>
                    <strong>{req.alias}</strong> · {req.provider} · scopes: <span className="font-mono">{req.scopes.join(', ')}</span>
                  </span>
                  <select
                    required
                    value={bindings[req.alias] ?? ''}
                    onChange={(e) => setBindings((prev) => ({ ...prev, [req.alias]: e.target.value }))}
                    aria-label={`Connection for ${req.alias}`}
                    className={field}
                  >
                    <option value="">Select workspace connector…</option>
                    {connectors
                      .filter((c) => c.provider === req.provider)
                      .map((c) => (
                        <option key={c.id} value={c.id}>{c.id} ({c.computedStatus})</option>
                      ))}
                  </select>
                </div>
              ))}
            </div>
          )}
          <label className="inline-flex items-center gap-2 text-xs">
            <input type="checkbox" checked={pinned} onChange={(e) => setPinned(e.target.checked)} className="accent-primary" />
            Pin instance to version {instTarget.version} (blocks automatic/accidental upgrades)
          </label>
          <div>
            <button type="submit" disabled={busy} className="inline-flex items-center gap-1.5 rounded-md bg-primary px-4 py-2 text-xs font-medium text-primary-foreground hover:opacity-90">
              <Play size={13} /> Instantiate workflow
            </button>
          </div>
        </form>
      )}

      <section className="space-y-3">
        <h2 className="text-base font-semibold">Template Catalog ({templateIds.length})</h2>
        {templateIds.length === 0 ? (
          <div className="rounded-lg border border-dashed border-border p-8 text-center text-sm text-muted-foreground">
            No templates yet. Open a saved workflow in the Builder and click &ldquo;Package as Template&rdquo;, or import a bundle.
          </div>
        ) : (
          templateIds.map((id) => {
            const list = (grouped.get(id) ?? []).slice().sort((a, b) => b.version - a.version);
            const head = heads.find((h) => h.id === id);
            const latest = list[0];
            return (
              <div key={id} className="rounded-lg border border-border bg-card p-4 space-y-3">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div>
                    <div className="font-semibold text-foreground flex items-center gap-2">
                      {latest.spec.name}
                      <span className="text-xs font-mono text-muted-foreground">{id}</span>
                      {head && (
                        <span className="rounded bg-emerald-500/15 px-2 py-0.5 text-[10px] font-bold text-emerald-700 dark:text-emerald-300">
                          ACTIVE v{head.currentVersion}
                        </span>
                      )}
                    </div>
                    {latest.spec.description && <p className="text-xs text-muted-foreground mt-0.5">{latest.spec.description}</p>}
                  </div>
                  {canAuthor && head && head.previousVersion ? (
                    <button type="button" disabled={busy} onClick={() => void rollback(id, 0)} className="inline-flex items-center gap-1 rounded border border-border px-2.5 py-1 text-xs hover:bg-secondary">
                      <RotateCcw size={12} /> Rollback to v{head.previousVersion}
                    </button>
                  ) : null}
                </div>
                <div className="divide-y divide-border text-xs">
                  {list.map((tv) => (
                    <div key={tv.version} className="py-2 flex flex-wrap items-center justify-between gap-2">
                      <div className="space-y-0.5">
                        <div className="flex items-center gap-2">
                          <span className="font-semibold">v{tv.version}</span>
                          <span className={`rounded px-1.5 py-0.5 text-[10px] font-bold ${tv.status === 'PUBLISHED' ? 'bg-primary/15 text-primary' : 'bg-secondary text-muted-foreground'}`}>
                            {tv.status}
                          </span>
                          <span className="text-muted-foreground">
                            {tv.spec.workflow.tasks.length} tasks · {(tv.spec.agents ?? []).length} agents · {(tv.spec.requiredConnections ?? []).length} connections
                          </span>
                        </div>
                        {(tv.spec.requiredConnections ?? []).length > 0 && (
                          <div className="text-muted-foreground">
                            Requires: {(tv.spec.requiredConnections ?? []).map((c) => `${c.alias} (${c.provider}: ${c.scopes.join(', ')})`).join(' · ')}
                          </div>
                        )}
                      </div>
                      <div className="flex flex-wrap items-center gap-2">
                        {canAuthor && tv.status !== 'PUBLISHED' && (
                          <button type="button" disabled={busy} onClick={() => void publish(id, tv.version)} className="rounded border border-primary/40 bg-primary/10 px-2.5 py-1 text-primary font-medium">
                            Publish
                          </button>
                        )}
                        {canInstantiate && tv.status === 'PUBLISHED' && (
                          <>
                            <button type="button" disabled={busy} onClick={() => void exportBundle(id, tv.version)} className="inline-flex items-center gap-1 rounded border border-border px-2.5 py-1 hover:bg-secondary">
                              <Download size={12} /> Export
                            </button>
                            <button
                              type="button"
                              disabled={busy}
                              onClick={() => { setInstTarget(tv); setWfName(tv.spec.workflow.name); setBindings({}); }}
                              className="inline-flex items-center gap-1 rounded bg-primary px-2.5 py-1 text-primary-foreground font-medium hover:opacity-90"
                            >
                              <Play size={12} /> Instantiate
                            </button>
                          </>
                        )}
                      </div>
                    </div>
                  ))}
                </div>
              </div>
            );
          })
        )}
      </section>

      <section className="space-y-3">
        <h2 className="text-base font-semibold">Workspace Instances ({instances.length})</h2>
        {instances.length === 0 ? (
          <p className="text-sm text-muted-foreground">No workflows instantiated from templates in this workspace.</p>
        ) : (
          <div className="rounded-lg border border-border bg-card divide-y divide-border text-xs">
            {instances.map((inst) => {
              const head = heads.find((h) => h.id === inst.templateId);
              const behind = head && head.currentVersion !== inst.templateVersion;
              return (
                <div key={inst.id} className="p-3 flex flex-wrap items-center justify-between gap-2">
                  <div className="space-y-0.5">
                    <div className="flex items-center gap-2">
                      <Link to={`/workflows/${encodeURIComponent(inst.workflowId)}`} className="font-semibold text-primary hover:underline">
                        {inst.workflowId}
                      </Link>
                      <span className="text-muted-foreground">from {inst.templateId}@v{inst.templateVersion}</span>
                      {inst.pinned && (
                        <span className="inline-flex items-center gap-1 rounded bg-amber-500/15 px-1.5 py-0.5 text-[10px] font-bold text-amber-700 dark:text-amber-300">
                          <Pin size={10} /> PINNED
                        </span>
                      )}
                      {behind && head && (
                        <span className="rounded bg-blue-500/15 px-1.5 py-0.5 text-[10px] font-semibold text-blue-700 dark:text-blue-300">
                          head is v{head.currentVersion}
                        </span>
                      )}
                    </div>
                    {inst.connectionBindings && Object.keys(inst.connectionBindings).length > 0 && (
                      <div className="text-muted-foreground">
                        Bindings: {Object.entries(inst.connectionBindings).map(([k, v]) => `${k}→${v}`).join(', ')}
                      </div>
                    )}
                  </div>
                  {canInstantiate && (
                    <div className="flex items-center gap-2">
                      <button type="button" disabled={busy} onClick={() => void togglePin(inst)} className="inline-flex items-center gap-1 rounded border border-border px-2.5 py-1 hover:bg-secondary">
                        {inst.pinned ? <><PinOff size={12} /> Unpin</> : <><Pin size={12} /> Pin</>}
                      </button>
                      {behind && (
                        <button type="button" disabled={busy} onClick={() => void upgradeInstance(inst)} className="inline-flex items-center gap-1 rounded border border-border px-2.5 py-1 hover:bg-secondary">
                          <ArrowUpCircle size={12} /> Upgrade to v{head?.currentVersion}
                        </button>
                      )}
                    </div>
                  )}
                </div>
              );
            })}
          </div>
        )}
      </section>

      <section className="space-y-3">
        <h2 className="text-base font-semibold flex items-center gap-2">
          <Globe size={18} className="text-primary" /> Published User-Facing Apps ({apps.length})
        </h2>
        {issuedToken && (
          <div role="status" className="rounded-lg border border-amber-500/40 bg-amber-500/10 p-3 text-xs space-y-1">
            <div className="font-semibold">Save the access key for &ldquo;{issuedToken.slug}&rdquo; now (shown once):</div>
            <div className="font-mono break-all select-all">{issuedToken.token}</div>
            <button type="button" onClick={() => setIssuedToken(null)} className="underline">Dismiss key</button>
          </div>
        )}
        {apps.length > 0 && (
          <div className="rounded-lg border border-border bg-card divide-y divide-border text-xs">
            {apps.map((app) => (
              <div key={app.slug} className="p-3 flex flex-wrap items-center justify-between gap-2">
                <div className="space-y-0.5">
                  <div className="flex items-center gap-2">
                    <span className="font-semibold text-foreground">{app.title}</span>
                    <span className="font-mono text-muted-foreground">/apps/{app.slug}</span>
                    <span className="rounded bg-secondary px-1.5 py-0.5 uppercase text-[10px] font-semibold">{app.mode}</span>
                    <span className={`rounded px-1.5 py-0.5 uppercase text-[10px] font-bold ${app.status === 'ACTIVE' ? 'bg-emerald-500/15 text-emerald-700 dark:text-emerald-300' : 'bg-red-500/15 text-red-700 dark:text-red-300'}`}>
                      {app.status} v{app.activeVersion}
                    </span>
                  </div>
                  <div className="text-muted-foreground">Template: {app.templateId}</div>
                </div>
                <div className="flex items-center gap-2">
                  <a href={`/apps/${encodeURIComponent(app.slug)}`} target="_blank" rel="noreferrer" className="rounded border border-border px-2.5 py-1 hover:bg-secondary">
                    Open app
                  </a>
                  {canAuthor && app.previousVersion ? (
                    <button type="button" disabled={busy} onClick={() => void rollbackApp(app.slug)} className="inline-flex items-center gap-1 rounded border border-border px-2.5 py-1 hover:bg-secondary">
                      <RotateCcw size={12} /> Rollback
                    </button>
                  ) : null}
                  {canInstantiate && app.status === 'ACTIVE' && (
                    <button type="button" disabled={busy} onClick={() => void revokeApp(app.slug)} className="inline-flex items-center gap-1 rounded border border-red-500/30 px-2.5 py-1 text-red-600 hover:bg-red-500/10">
                      <Ban size={12} /> Revoke
                    </button>
                  )}
                </div>
              </div>
            ))}
          </div>
        )}
        {canAuthor && instances.some((i) => i.pinned) && (
          <form onSubmit={publishApp} className="rounded-lg border border-border bg-card p-4 grid grid-cols-1 md:grid-cols-2 gap-3 text-xs">
            <input required pattern="[a-z0-9][a-z0-9-]{1,63}" placeholder="App slug (e.g. weekly-brief)" aria-label="App slug" value={appSlug} onChange={(e) => setAppSlug(e.target.value)} className={field} />
            <input required placeholder="App title" aria-label="App title" value={appTitle} onChange={(e) => setAppTitle(e.target.value)} className={field} />
            <select required value={appInstId} onChange={(e) => setAppInstId(e.target.value)} aria-label="Pinned template instance" className={field}>
              <option value="">Select pinned template instance…</option>
              {instances.filter((i) => i.pinned).map((i) => (
                <option key={i.id} value={i.id}>{i.workflowId} ({i.templateId}@v{i.templateVersion})</option>
              ))}
            </select>
            <select value={appMode} onChange={(e) => setAppMode(e.target.value as 'form' | 'chat' | 'report')} aria-label="App view mode" className={field}>
              <option value="form">Form view</option>
              <option value="chat">Chat view</option>
              <option value="report">Report view</option>
            </select>
            <input placeholder="Allowed output fields (comma-separated, optional)" aria-label="Allowed outputs" value={appOutputs} onChange={(e) => setAppOutputs(e.target.value)} className={`${field} md:col-span-2`} />
            <div className="md:col-span-2">
              <button type="submit" disabled={busy} className="rounded-md bg-primary px-4 py-2 text-xs font-medium text-primary-foreground hover:opacity-90">
                Publish app release
              </button>
            </div>
          </form>
        )}
      </section>
    </div>
  );
}

