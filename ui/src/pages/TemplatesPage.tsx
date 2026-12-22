import { useCallback, useEffect, useState, type FormEvent } from 'react';
import { Link } from 'react-router-dom';
import { Package, Download, Upload, RotateCcw, ArrowUpCircle, Pin, PinOff, CheckCircle2, Play, Globe, Ban, ShieldAlert, Eye } from 'lucide-react';
import { PageHeader, StatusBadge, ErrorAlert } from '@/components/ui/primitives';
import { ConfirmDialog } from '@/components/ui/ConfirmDialog';
import { useSession } from '@/context/SessionContext';
import { getCapabilities } from '@/lib/permissions';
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

interface AppReleaseSummary {
  slug: string;
  releaseVersion: number;
  templateId: string;
  templateVersion: number;
  workflowId: string;
  allowedInputs?: Record<string, FieldSpec>;
  allowedOutputs?: string[];
  allowArtifacts: boolean;
  allowFiles: boolean;
  createdBy?: string;
  createdAt: string;
}

const field = 'rounded-md border border-input bg-background px-3 py-1.5 text-sm text-foreground placeholder:text-muted-foreground focus:outline-none focus:border-primary focus:ring-2 focus:ring-primary/20 transition-colors';

export default function TemplatesPage() {
  const { role: sessionRole } = useSession();
  const caps = getCapabilities(sessionRole);
  const canAuthor = !sessionRole || caps.canAuthor;
  const canInstantiate = !sessionRole || caps.canInstantiate;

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
  const [appAllowArtifacts, setAppAllowArtifacts] = useState(false);
  const [appAllowFiles, setAppAllowFiles] = useState(false);
  const [appRotateToken, setAppRotateToken] = useState(false);
  const [inspectedApp, setInspectedApp] = useState<{ slug: string; releases: AppReleaseSummary[] } | null>(null);
  const [pendingConfirm, setPendingConfirm] = useState<
    | { kind: 'revoke'; slug: string }
    | { kind: 'rollback'; slug: string }
    | null
  >(null);
  const [issuedToken, setIssuedToken] = useState<{ slug: string; token: string } | null>(null);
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
      const [tplRes, instRes, connRes, appsRes] = await Promise.all([
        api.get<{ heads: TemplateHead[]; versions: TemplateVersion[] }>('/templates'),
        api.get<TemplateInstance[]>('/template-instances'),
        api.get<ConnectorOption[]>('/connectors').catch(() => ({ data: [] })),
        api.get<PublishedApp[]>('/published-apps').catch(() => ({ data: [] })),
      ]);
      setHeads(Array.isArray(tplRes.data?.heads) ? tplRes.data.heads : []);
      setVersions(Array.isArray(tplRes.data?.versions) ? tplRes.data.versions : []);
      setInstances(Array.isArray(instRes.data) ? instRes.data : []);
      setConnectors(Array.isArray(connRes.data) ? connRes.data : []);
      setApps(Array.isArray(appsRes.data) ? appsRes.data : []);
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Failed to load templates');
    }
  }, []);

  useEffect(() => {
    queueMicrotask(() => void load());
  }, [load]);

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

  const inspectAppReleases = async (slug: string) => {
    if (inspectedApp?.slug === slug) {
      setInspectedApp(null);
      return;
    }
    setError('');
    try {
      const { data } = await api.get<{ app: PublishedApp; releases: AppReleaseSummary[] }>(
        `/published-apps/${encodeURIComponent(slug)}`,
      );
      setInspectedApp({ slug, releases: Array.isArray(data?.releases) ? data.releases : [] });
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Could not load app release policy.');
    }
  };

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
        allowArtifacts: appAllowArtifacts,
        allowFiles: appAllowFiles,
        rotateToken: appRotateToken,
      });
      if (data.appToken) {
        setIssuedToken({ slug: data.app.slug, token: data.appToken });
      }
      setStatusMsg(`Published app "${data.app.slug}" release v${data.app.activeVersion}.`);
      setAppSlug('');
      setAppTitle('');
      setAppOutputs('');
      setAppAllowArtifacts(false);
      setAppAllowFiles(false);
      setAppRotateToken(false);
    });
  };

  const executeConfirmedAppAction = () => {
    if (!pendingConfirm) return;
    const action = pendingConfirm;
    setPendingConfirm(null);
    if (action.kind === 'rollback') {
      void runAction(async () => {
        const { data } = await api.post<PublishedApp>(
          `/published-apps/${encodeURIComponent(action.slug)}/rollback`,
          { targetVersion: 0 },
        );
        setStatusMsg(`Rolled back app "${action.slug}" to release v${data.activeVersion}.`);
      });
    } else {
      void runAction(async () => {
        await api.post(`/published-apps/${encodeURIComponent(action.slug)}/revoke`);
        setStatusMsg(`Revoked app "${action.slug}". Its access key no longer works.`);
      });
    }
  };

  const selectedInstance = instances.find((i) => i.id === appInstId);
  const selectedTemplateVer = selectedInstance
    ? versions.find((v) => v.id === selectedInstance.templateId && v.version === selectedInstance.templateVersion)
    : undefined;
  const existingAppMatch = apps.find((a) => a.slug === appSlug.trim());

  const grouped = new Map<string, TemplateVersion[]>();
  for (const v of versions) {
    const arr = grouped.get(v.id) ?? [];
    arr.push(v);
    grouped.set(v.id, arr);
  }
  const templateIds = Array.from(grouped.keys()).sort();

  return (
    <div className="px-6 sm:px-8 py-7 max-w-[1440px] w-full mx-auto space-y-7">
      <PageHeader
        eyebrow="BLUEPRINTS & APPS"
        title="Reusable Templates"
        description="Publish versioned workflow compositions, transfer portable bundles, and launch standalone user-facing apps."
        icon={<Package size={20} className="text-primary" />}
        actions={
          canAuthor && (
            <label className="inline-flex items-center gap-1.5 h-8 rounded-md border border-border bg-card px-3 text-xs font-medium text-foreground hover:bg-secondary cursor-pointer transition-colors">
              <Upload size={13} /> Import bundle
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
          )
        }
      />

      {sessionRole && !canInstantiate && (
        <p role="note" className="rounded-lg border border-border bg-muted/50 px-3.5 py-2.5 text-xs text-muted-foreground">
          Read-only view: publishing requires builder or owner; instantiating and upgrading require operator, builder, or owner.
        </p>
      )}
      {error && <ErrorAlert message={error} />}
      {statusMsg && (
        <div role="status" className="rounded-lg border border-success-border bg-success-bg px-4 py-2.5 text-xs text-success-text font-medium flex items-center gap-2">
          <CheckCircle2 size={14} /> {statusMsg}
        </div>
      )}

      {instTarget && (
        <form onSubmit={submitInstantiate} className="rounded-xl border border-primary/40 bg-card p-5 space-y-4">
          <div className="flex items-center justify-between">
            <h2 className="text-sm font-semibold text-foreground">Instantiate {instTarget.spec.name} (v{instTarget.version})</h2>
            <button type="button" onClick={() => setInstTarget(null)} className="text-xs text-muted-foreground hover:text-foreground">Cancel</button>
          </div>
          <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
            <label className="space-y-1 text-xs">
              <span className="font-semibold block text-foreground">New Workflow ID (optional)</span>
              <input value={wfId} onChange={(e) => setWfId(e.target.value)} placeholder="auto-generated" className={`${field} w-full`} />
            </label>
            <label className="space-y-1 text-xs">
              <span className="font-semibold block text-foreground">Workflow Name</span>
              <input value={wfName} onChange={(e) => setWfName(e.target.value)} placeholder={instTarget.spec.workflow.name} className={`${field} w-full`} />
            </label>
          </div>
          {(instTarget.spec.requiredConnections ?? []).length > 0 && (
            <div className="space-y-2">
              <div className="text-xs font-semibold text-foreground">Bind workspace connections</div>
              {(instTarget.spec.requiredConnections ?? []).map((req) => (
                <div key={req.alias} className="grid grid-cols-1 md:grid-cols-2 gap-2 items-center text-xs">
                  <span className="text-foreground">
                    <strong>{req.alias}</strong> · {req.provider} · scopes: <span className="font-mono text-muted-foreground">{req.scopes.join(', ')}</span>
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
          <label className="inline-flex items-center gap-2 text-xs text-foreground">
            <input type="checkbox" checked={pinned} onChange={(e) => setPinned(e.target.checked)} className="accent-primary" />
            Pin instance to version {instTarget.version} (blocks accidental upgrades)
          </label>
          <div>
            <button type="submit" disabled={busy} className="inline-flex items-center gap-1.5 rounded-md bg-primary px-4 py-2 text-xs font-medium text-primary-foreground hover:bg-primary-hover">
              <Play size={13} /> Instantiate workflow
            </button>
          </div>
        </form>
      )}

      <section className="space-y-3">
        <h2 className="font-display text-xl font-medium text-foreground border-b border-border pb-2">Template Catalog ({templateIds.length})</h2>
        {templateIds.length === 0 ? (
          <div className="rounded-xl border border-dashed border-border bg-card p-8 text-center text-sm text-muted-foreground">
            No templates yet. Open a saved workflow in the Builder and click &ldquo;Package as Template&rdquo;, or import a bundle.
          </div>
        ) : (
          templateIds.map((id) => {
            const list = (grouped.get(id) ?? []).slice().sort((a, b) => b.version - a.version);
            const head = heads.find((h) => h.id === id);
            const latest = list[0];
            return (
              <div key={id} className="rounded-xl border border-border bg-card overflow-hidden">
                <div className="px-5 py-3.5 border-b border-border bg-muted/30 flex flex-wrap items-center justify-between gap-2">
                  <div>
                    <div className="font-semibold text-foreground flex flex-wrap items-center gap-2">
                      {latest.spec.name}
                      <span className="text-xs font-mono text-muted-foreground">{id}</span>
                      {head && <StatusBadge tone="success">ACTIVE v{head.currentVersion}</StatusBadge>}
                    </div>
                    {latest.spec.description && <p className="text-xs text-muted-foreground mt-0.5">{latest.spec.description}</p>}
                  </div>
                  {canAuthor && head && head.previousVersion ? (
                    <button type="button" disabled={busy} onClick={() => void rollback(id, 0)} className="inline-flex items-center gap-1 rounded-md border border-border bg-card px-2.5 py-1 text-xs font-medium hover:bg-secondary">
                      <RotateCcw size={12} /> Rollback to v{head.previousVersion}
                    </button>
                  ) : null}
                </div>
                <div className="divide-y divide-border text-xs px-5">
                  {list.map((tv) => (
                    <div key={tv.version} className="py-3 flex flex-wrap items-center justify-between gap-2">
                      <div className="space-y-0.5">
                        <div className="flex flex-wrap items-center gap-2">
                          <span className="font-semibold text-foreground tabular-nums">v{tv.version}</span>
                          <StatusBadge status={tv.status} />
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
                          <button type="button" disabled={busy} onClick={() => void publish(id, tv.version)} className="rounded-md border border-primary/40 bg-primary-soft px-2.5 py-1 text-primary font-medium">
                            Publish
                          </button>
                        )}
                        {canInstantiate && tv.status === 'PUBLISHED' && (
                          <>
                            <button type="button" disabled={busy} onClick={() => void exportBundle(id, tv.version)} className="inline-flex items-center gap-1 rounded-md border border-border bg-card px-2.5 py-1 font-medium hover:bg-secondary">
                              <Download size={12} /> Export
                            </button>
                            <button
                              type="button"
                              disabled={busy}
                              onClick={() => { setInstTarget(tv); setWfName(tv.spec.workflow.name); setBindings({}); }}
                              className="inline-flex items-center gap-1 rounded-md bg-primary px-2.5 py-1 text-primary-foreground font-medium hover:bg-primary-hover"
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
        <h2 className="font-display text-xl font-medium text-foreground border-b border-border pb-2">Workspace Instances ({instances.length})</h2>
        {instances.length === 0 ? (
          <p className="text-sm text-muted-foreground">No workflows instantiated from templates in this workspace.</p>
        ) : (
          <div className="rounded-xl border border-border bg-card divide-y divide-border text-xs overflow-hidden">
            {instances.map((inst) => {
              const head = heads.find((h) => h.id === inst.templateId);
              const behind = head && head.currentVersion !== inst.templateVersion;
              return (
                <div key={inst.id} className="px-5 py-3.5 flex flex-wrap items-center justify-between gap-2">
                  <div className="space-y-0.5">
                    <div className="flex flex-wrap items-center gap-2">
                      <Link to={`/workflows/${encodeURIComponent(inst.workflowId)}`} className="font-semibold text-primary hover:underline">
                        {inst.workflowId}
                      </Link>
                      <span className="text-muted-foreground font-mono text-[11px]">from {inst.templateId}@v{inst.templateVersion}</span>
                      {inst.pinned && (
                        <StatusBadge tone="warning"><Pin size={10} /> PINNED</StatusBadge>
                      )}
                      {behind && head && (
                        <StatusBadge tone="info">head is v{head.currentVersion}</StatusBadge>
                      )}
                    </div>
                    {inst.connectionBindings && Object.keys(inst.connectionBindings).length > 0 && (
                      <div className="text-muted-foreground font-mono text-[11px]">
                        Bindings: {Object.entries(inst.connectionBindings).map(([k, v]) => `${k}→${v}`).join(', ')}
                      </div>
                    )}
                  </div>
                  {canInstantiate && (
                    <div className="flex items-center gap-2">
                      <button type="button" disabled={busy} onClick={() => void togglePin(inst)} className="inline-flex items-center gap-1 rounded-md border border-border bg-card px-2.5 py-1 font-medium hover:bg-secondary">
                        {inst.pinned ? <><PinOff size={12} /> Unpin</> : <><Pin size={12} /> Pin</>}
                      </button>
                      {behind && (
                        <button type="button" disabled={busy} onClick={() => void upgradeInstance(inst)} className="inline-flex items-center gap-1 rounded-md border border-border bg-card px-2.5 py-1 font-medium hover:bg-secondary">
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
        <h2 className="font-display text-xl font-medium text-foreground border-b border-border pb-2 flex items-center gap-2">
          <Globe size={17} className="text-primary" /> Published User-Facing Apps ({apps.length})
        </h2>
        {issuedToken && (
          <div role="status" className="rounded-xl border border-warning-border bg-warning-bg p-4 text-xs space-y-2 text-warning-text">
            <div className="font-semibold">Save the access key for &ldquo;{issuedToken.slug}&rdquo; now (shown once):</div>
            <div className="font-mono break-all select-all rounded-md border border-warning-border bg-card px-3 py-2 text-foreground">
              {issuedToken.token}
            </div>
            <button type="button" onClick={() => setIssuedToken(null)} className="font-semibold underline">Dismiss key</button>
          </div>
        )}
        {apps.length > 0 && (
          <div className="rounded-xl border border-border bg-card divide-y divide-border text-xs overflow-hidden">
            {apps.map((app) => (
              <div key={app.slug} className="px-5 py-3.5 flex flex-wrap items-center justify-between gap-2">
                <div className="space-y-0.5">
                  <div className="flex flex-wrap items-center gap-2">
                    <span className="font-semibold text-foreground">{app.title}</span>
                    <span className="font-mono text-[11px] text-muted-foreground">/apps/{app.slug}</span>
                    <span className="rounded-md border border-border bg-secondary px-1.5 py-0.5 uppercase text-[10px] font-semibold text-foreground">
                      {app.mode}
                    </span>
                    <StatusBadge status={app.status}>{app.status} v{app.activeVersion}</StatusBadge>
                  </div>
                  <div className="text-muted-foreground font-mono text-[11px]">Template: {app.templateId}</div>
                </div>
                <div className="flex flex-wrap items-center gap-2">
                  <button
                    type="button"
                    onClick={() => void inspectAppReleases(app.slug)}
                    className="inline-flex items-center gap-1 rounded-md border border-border bg-card px-2.5 py-1 font-medium hover:bg-secondary"
                  >
                    <Eye size={12} /> {inspectedApp?.slug === app.slug ? 'Hide policy' : 'Policy'}
                  </button>
                  <a href={`/apps/${encodeURIComponent(app.slug)}`} target="_blank" rel="noreferrer" className="rounded-md border border-border bg-card px-2.5 py-1 font-medium hover:bg-secondary">
                    Open app
                  </a>
                  {canAuthor && app.previousVersion ? (
                    <button type="button" disabled={busy} onClick={() => setPendingConfirm({ kind: 'rollback', slug: app.slug })} className="inline-flex items-center gap-1 rounded-md border border-border bg-card px-2.5 py-1 font-medium hover:bg-secondary">
                      <RotateCcw size={12} /> Rollback
                    </button>
                  ) : null}
                  {canInstantiate && app.status === 'ACTIVE' && (
                    <button type="button" disabled={busy} onClick={() => setPendingConfirm({ kind: 'revoke', slug: app.slug })} className="inline-flex items-center gap-1 rounded-md border border-danger-border bg-danger-bg px-2.5 py-1 font-medium text-danger-text hover:opacity-90">
                      <Ban size={12} /> Revoke
                    </button>
                  )}
                </div>
                {inspectedApp?.slug === app.slug && (
                  <div className="w-full mt-2 rounded-md border border-border bg-muted/30 p-3 space-y-2">
                    <div className="font-semibold text-foreground">Release history &amp; exposure policy</div>
                    {inspectedApp.releases.length === 0 ? (
                      <p className="text-muted-foreground">No release records found.</p>
                    ) : (
                      <ul className="space-y-1.5">
                        {inspectedApp.releases.map((rel) => (
                          <li key={rel.releaseVersion} className="flex flex-wrap items-center gap-x-3 gap-y-1 font-mono text-[11px] text-muted-foreground">
                            <span className="font-semibold text-foreground">v{rel.releaseVersion}</span>
                            <span>{rel.templateId}@v{rel.templateVersion}</span>
                            <span>artifacts: {rel.allowArtifacts ? 'allowed' : 'off'}</span>
                            <span>files: {rel.allowFiles ? 'allowed' : 'off'}</span>
                            <span>outputs: {rel.allowedOutputs?.length ? rel.allowedOutputs.join(', ') : 'default allowlist'}</span>
                            {canAuthor && rel.releaseVersion === app.activeVersion && (
                              <button
                                type="button"
                                onClick={() => {
                                  const matchInst = instances.find((i) => i.workflowId === rel.workflowId && i.pinned);
                                  setAppSlug(app.slug);
                                  setAppTitle(app.title);
                                  setAppMode(app.mode);
                                  if (matchInst) setAppInstId(matchInst.id);
                                  setAppOutputs((rel.allowedOutputs ?? []).join(', '));
                                  setAppAllowArtifacts(Boolean(rel.allowArtifacts));
                                  setAppAllowFiles(Boolean(rel.allowFiles));
                                  setAppRotateToken(false);
                                }}
                                className="ml-auto font-sans text-[11px] text-primary hover:underline font-medium"
                              >
                                Pre-fill new release
                              </button>
                            )}
                          </li>
                        ))}
                      </ul>
                    )}
                  </div>
                )}
              </div>
            ))}
          </div>
        )}
        {canAuthor && instances.some((i) => i.pinned) && (
          <form onSubmit={publishApp} className="rounded-xl border border-border bg-card p-5 space-y-4 text-xs">
            <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
              <label className="block space-y-1">
                <span className="font-medium text-foreground">App slug</span>
                <input required pattern="[a-z0-9][a-z0-9-]{1,63}" placeholder="weekly-brief" aria-label="App slug" value={appSlug} onChange={(e) => setAppSlug(e.target.value)} className={`${field} w-full`} />
              </label>
              <label className="block space-y-1">
                <span className="font-medium text-foreground">App title</span>
                <input required placeholder="Weekly Brief" aria-label="App title" value={appTitle} onChange={(e) => setAppTitle(e.target.value)} className={`${field} w-full`} />
              </label>
              <label className="block space-y-1">
                <span className="font-medium text-foreground">Pinned template instance</span>
                <select required value={appInstId} onChange={(e) => setAppInstId(e.target.value)} aria-label="Pinned template instance" className={`${field} w-full`}>
                  <option value="">Select pinned template instance…</option>
                  {instances.filter((i) => i.pinned).map((i) => (
                    <option key={i.id} value={i.id}>{i.workflowId} ({i.templateId}@v{i.templateVersion})</option>
                  ))}
                </select>
              </label>
              <label className="block space-y-1">
                <span className="font-medium text-foreground">App view mode</span>
                <select value={appMode} onChange={(e) => setAppMode(e.target.value as 'form' | 'chat' | 'report')} aria-label="App view mode" className={`${field} w-full`}>
                  <option value="form">Form view</option>
                  <option value="chat">Chat view</option>
                  <option value="report">Report view</option>
                </select>
              </label>
              <label className="block space-y-1 md:col-span-2">
                <span className="font-medium text-foreground">Allowed output fields (comma-separated, optional)</span>
                <input placeholder="Leave blank for server default output allowlist" aria-label="Allowed outputs" value={appOutputs} onChange={(e) => setAppOutputs(e.target.value)} className={`${field} w-full`} />
              </label>
            </div>

            <div className="rounded-lg border border-border bg-muted/25 p-3.5 space-y-2.5">
              <div className="font-semibold text-foreground flex items-center gap-1.5">
                <ShieldAlert size={13} className="text-warning-text" /> Release policy &amp; exposure review
              </div>
              <div className="flex flex-wrap gap-x-5 gap-y-2">
                <label className="inline-flex items-center gap-2 cursor-pointer">
                  <input type="checkbox" checked={appAllowArtifacts} onChange={(e) => setAppAllowArtifacts(e.target.checked)} className="accent-primary" />
                  <span>Allow JSON artifact downloads</span>
                </label>
                <label className="inline-flex items-center gap-2 cursor-pointer">
                  <input type="checkbox" checked={appAllowFiles} onChange={(e) => setAppAllowFiles(e.target.checked)} className="accent-primary" />
                  <span>Allow generated file downloads</span>
                </label>
                {existingAppMatch && (
                  <label className="inline-flex items-center gap-2 cursor-pointer text-warning-text">
                    <input type="checkbox" checked={appRotateToken} onChange={(e) => setAppRotateToken(e.target.checked)} className="accent-primary" />
                    <span>Rotate access key (invalidates existing key)</span>
                  </label>
                )}
              </div>
              <p className="text-[11px] text-muted-foreground">
                Downloads default to <strong>off</strong> in this form for explicit least-privilege review.{' '}
                {selectedTemplateVer ? (
                  <>
                    Pinned <span className="font-mono">{selectedTemplateVer.id}@v{selectedTemplateVer.version}</span>
                    {selectedTemplateVer.spec.inputSchema
                      ? ` exposes inputs: ${Object.keys(selectedTemplateVer.spec.inputSchema).join(', ') || 'none'}.`
                      : ' declares no explicit input schema.'}
                    {(selectedTemplateVer.spec.requiredConnections ?? []).length > 0 &&
                      ` Requires connectors: ${(selectedTemplateVer.spec.requiredConnections ?? []).map((c) => c.alias).join(', ')}.`}
                  </>
                ) : (
                  'Select a pinned instance to review its inputs and connector dependencies.'
                )}
              </p>
            </div>

            <div>
              <button type="submit" disabled={busy} className="rounded-md bg-primary px-4 py-2 text-xs font-medium text-primary-foreground hover:bg-primary-hover">
                Publish app release
              </button>
            </div>
          </form>
        )}
      </section>

      <ConfirmDialog
        open={pendingConfirm !== null}
        onOpenChange={(open) => { if (!open) setPendingConfirm(null); }}
        title={pendingConfirm?.kind === 'revoke' ? 'Revoke published app?' : 'Rollback app release?'}
        description={
          pendingConfirm?.kind === 'revoke'
            ? `Revoking "${pendingConfirm.slug}" immediately invalidates its scoped access key.`
            : `Rolling back "${pendingConfirm?.slug ?? ''}" switches active traffic to its previous release version.`
        }
        confirmLabel={pendingConfirm?.kind === 'revoke' ? 'Revoke app' : 'Rollback release'}
        tone={pendingConfirm?.kind === 'revoke' ? 'danger' : 'primary'}
        onConfirm={executeConfirmedAppAction}
      />
    </div>
  );
}
