import { useEffect, useState, type FormEvent } from 'react';
import { useSearchParams } from 'react-router-dom';
import { Shield, Cpu, Search, Users, Loader2, Plus, X, CheckCircle2, AlertCircle, Pencil } from 'lucide-react';
import { useWorkflowStore } from '@/store/useWorkflowStore';
import { PageHeader, ErrorAlert, EmptyState } from '@/components/ui/primitives';
import { Skeleton } from '@/components/ui/Skeleton';
import api from '@/api/client';
import type { Agent } from '@/types';

interface ToolAction {
  name: string;
  description?: string;
}

const ROLES = ['EXECUTOR', 'RESEARCHER', 'PLANNER', 'REVIEWER', 'EVALUATOR'] as const;
const field = 'w-full rounded-md border border-input bg-background px-3 py-1.5 text-sm text-foreground placeholder:text-muted-foreground focus:outline-none focus:border-primary focus:ring-2 focus:ring-primary/20 transition-colors';

function agentTools(agent: Agent): string[] {
  if (Array.isArray(agent.tools) && agent.tools.length > 0) return agent.tools;
  const caps = agent.config?.capabilities;
  return Array.isArray(caps) ? caps.filter((c): c is string => typeof c === 'string') : [];
}

export default function AgentsPage() {
  const [searchParams, setSearchParams] = useSearchParams();
  const { agents, fetchAgents, providers, fetchProviders } = useWorkflowStore();
  const [search, setSearch] = useState('');
  const [sessionRole, setSessionRole] = useState('');
  const [availableTools, setAvailableTools] = useState<ToolAction[]>([]);
  const [showForm, setShowForm] = useState(false);

  const [agentId, setAgentId] = useState('');
  const [name, setName] = useState('');
  const [description, setDescription] = useState('');
  const [role, setRole] = useState<string>('EXECUTOR');
  const [provider, setProvider] = useState('');
  const [model, setModel] = useState('');
  const [systemPrompt, setSystemPrompt] = useState('');
  const [selectedTools, setSelectedTools] = useState<string[]>([]);
  const [customTool, setCustomTool] = useState('');
  const [credentialScope, setCredentialScope] = useState('');
  const [saving, setSaving] = useState(false);
  const [formError, setFormError] = useState('');
  const [formSuccess, setFormSuccess] = useState('');

  useEffect(() => {
    void fetchAgents();
    void fetchProviders();
    const controller = new AbortController();
    api.get<{ role: string }>('/session', { signal: controller.signal })
      .then(({ data }) => setSessionRole(data.role))
      .catch(() => {});
    api.get<ToolAction[]>('/tools', { signal: controller.signal })
      .then(({ data }) => setAvailableTools(Array.isArray(data) ? data : []))
      .catch(() => {});
    return () => controller.abort();
  }, [fetchAgents, fetchProviders]);

  const canManage = sessionRole === 'owner' || sessionRole === 'builder';

  useEffect(() => {
    if (canManage && searchParams.get('new') === '1') {
      queueMicrotask(() => {
        setShowForm(true);
        const next = new URLSearchParams(searchParams);
        next.delete('new');
        setSearchParams(next, { replace: true });
      });
    }
  }, [canManage, searchParams, setSearchParams]);

  const resetForm = () => {
    setAgentId('');
    setName('');
    setDescription('');
    setRole('EXECUTOR');
    setProvider('');
    setModel('');
    setSystemPrompt('');
    setSelectedTools([]);
    setCustomTool('');
    setCredentialScope('');
    setFormError('');
  };

  const openEdit = (agent: Agent) => {
    setAgentId(agent.id);
    setName(agent.name || '');
    setDescription(agent.description || '');
    setRole(ROLES.includes(agent.role as (typeof ROLES)[number]) ? agent.role : 'EXECUTOR');
    setProvider(agent.provider || '');
    setModel(agent.model || '');
    setSystemPrompt(agent.systemPrompt || '');
    setSelectedTools(agentTools(agent));
    const scope = agent.config?.credentialScope;
    setCredentialScope(typeof scope === 'string' ? scope : '');
    setFormError('');
    setFormSuccess('');
    setShowForm(true);
  };

  const toggleTool = (toolName: string) => {
    setSelectedTools((prev) =>
      prev.includes(toolName) ? prev.filter((t) => t !== toolName) : [...prev, toolName]
    );
  };

  const addCustomTool = () => {
    const cleaned = customTool.trim();
    if (!cleaned) return;
    if (!selectedTools.includes(cleaned)) {
      setSelectedTools((prev) => [...prev, cleaned]);
    }
    setCustomTool('');
  };

  const submitAgent = async (e: FormEvent) => {
    e.preventDefault();
    setFormError('');
    setFormSuccess('');
    if ((provider.trim() === '') !== (model.trim() === '')) {
      setFormError('Select both a provider and a model, or leave both empty.');
      return;
    }
    setSaving(true);
    try {
      const { data: draft } = await api.post<{ id: string; version: number }>('/catalog/agents', {
        id: agentId.trim(),
        name: name.trim(),
        description: description.trim() || undefined,
        role,
        provider: provider.trim() || undefined,
        model: model.trim() || undefined,
        systemPrompt: systemPrompt.trim() || undefined,
        capabilities: selectedTools.length > 0 ? selectedTools : undefined,
        credentialScope: credentialScope.trim() || undefined,
      });
      await api.post(`/catalog/agents/${encodeURIComponent(draft.id)}/versions/${draft.version}/publish`);
      setFormSuccess(`Agent "${name.trim()}" published as version ${draft.version}.`);
      setShowForm(false);
      resetForm();
      await fetchAgents();
    } catch (err) {
      setFormError(err instanceof Error ? err.message : 'Failed to save and publish agent.');
    } finally {
      setSaving(false);
    }
  };

  const providerModels = providers.data.find((p) => p.name === provider)?.models ?? [];

  const filtered = agents.data.filter(
    (a) =>
      a.name?.toLowerCase().includes(search.toLowerCase()) ||
      a.role?.toLowerCase().includes(search.toLowerCase()) ||
      a.provider?.toLowerCase().includes(search.toLowerCase()) ||
      a.id?.toLowerCase().includes(search.toLowerCase())
  );

  if (agents.isLoading) {
    return (
      <div className="px-6 sm:px-8 py-7 max-w-[1440px] w-full mx-auto space-y-6" role="status" aria-label="Loading agents">
        <Skeleton className="h-12 w-64" />
        <div className="grid grid-cols-1 md:grid-cols-2 lg:grid-cols-3 gap-5">
          {Array.from({ length: 6 }).map((_, i) => (
            <div key={i} className="editorial-card-static p-5 space-y-3">
              <Skeleton className="h-5 w-40" />
              <Skeleton className="h-3 w-full" />
              <Skeleton className="h-3 w-2/3" />
              <Skeleton className="h-6 w-24" />
            </div>
          ))}
        </div>
      </div>
    );
  }

  if (agents.error) {
    return (
      <div className="p-6 max-w-[1440px] mx-auto">
        <ErrorAlert title="Failed to Load Agents" message={agents.error} onRetry={fetchAgents} />
      </div>
    );
  }

  return (
    <div className="px-6 sm:px-8 py-7 max-w-[1440px] w-full mx-auto space-y-6">
      <PageHeader
        eyebrow="CATALOG / SPECIALISTS"
        title="Agent Registry"
        description="Create, configure, and publish versioned specialist agents with assigned models and tools."
        actions={
          <>
            <span className="text-xs font-medium text-muted-foreground bg-card px-2.5 py-1 rounded-md border border-border tabular-nums">
              {agents.data.length} registered
            </span>
            {canManage && (
              <button
                type="button"
                onClick={() => { resetForm(); setFormSuccess(''); setShowForm((v) => !v); }}
                className="inline-flex items-center gap-1.5 h-8 rounded-md bg-primary px-3 text-xs font-medium text-primary-foreground hover:bg-primary-hover transition-colors"
              >
                <Plus size={14} /> Create agent
              </button>
            )}
          </>
        }
      />

      {sessionRole && !canManage && (
        <p role="note" className="rounded-lg border border-border bg-muted/50 px-3.5 py-2.5 text-xs text-muted-foreground">
          Read-only view: creating or configuring agents requires the builder or owner role.
        </p>
      )}

      {formSuccess && (
        <div role="status" className="rounded-lg border border-success-border bg-success-bg px-4 py-2.5 text-xs text-success-text flex items-center gap-2 font-medium">
          <CheckCircle2 size={14} /> {formSuccess}
        </div>
      )}

      {showForm && canManage && (
        <form onSubmit={submitAgent} className="rounded-md border border-border-strong bg-card p-6 space-y-4">
          <div className="flex items-center justify-between">
            <h2 className="font-display text-lg font-medium text-foreground">Configure &amp; publish agent</h2>
            <button type="button" onClick={() => setShowForm(false)} className="p-1 rounded-md hover:bg-secondary text-muted-foreground" aria-label="Close agent form">
              <X size={16} />
            </button>
          </div>
          {formError && (
            <div role="alert" className="rounded-md border border-danger-border bg-danger-bg px-3 py-2 text-xs text-danger-text flex items-center gap-2">
              <AlertCircle size={14} /> {formError}
            </div>
          )}
          <div className="grid grid-cols-1 md:grid-cols-2 gap-4">
            <label className="space-y-1">
              <span className="text-xs font-semibold text-foreground">Agent ID</span>
              <input required pattern="[a-zA-Z0-9][a-zA-Z0-9_.-]*" placeholder="e.g. ops-analyst" value={agentId} onChange={(e) => setAgentId(e.target.value)} className={field} />
            </label>
            <label className="space-y-1">
              <span className="text-xs font-semibold text-foreground">Display name</span>
              <input required placeholder="e.g. Operations Analyst" value={name} onChange={(e) => setName(e.target.value)} className={field} />
            </label>
            <label className="space-y-1">
              <span className="text-xs font-semibold text-foreground">Role</span>
              <select value={role} onChange={(e) => setRole(e.target.value)} className={field}>
                {ROLES.map((r) => <option key={r} value={r}>{r}</option>)}
              </select>
            </label>
            <label className="space-y-1">
              <span className="text-xs font-semibold text-foreground">Credential scope (optional)</span>
              <input placeholder="e.g. ops_team" value={credentialScope} onChange={(e) => setCredentialScope(e.target.value)} className={field} />
            </label>
            <label className="space-y-1">
              <span className="text-xs font-semibold text-foreground">Provider</span>
              <select value={provider} onChange={(e) => { setProvider(e.target.value); setModel(''); }} className={field}>
                <option value="">None (routed at runtime)</option>
                {providers.data.map((p) => <option key={p.name} value={p.name}>{p.name}</option>)}
                {provider && !providers.data.some((p) => p.name === provider) && <option value={provider}>{provider}</option>}
              </select>
            </label>
            <label className="space-y-1">
              <span className="text-xs font-semibold text-foreground">Model</span>
              {providerModels.length > 0 ? (
                <select value={model} onChange={(e) => setModel(e.target.value)} className={field}>
                  <option value="">Select model…</option>
                  {providerModels.map((m) => <option key={m} value={m}>{m}</option>)}
                </select>
              ) : (
                <input placeholder="Model name" value={model} onChange={(e) => setModel(e.target.value)} className={field} />
              )}
            </label>
            <label className="space-y-1 md:col-span-2">
              <span className="text-xs font-semibold text-foreground">Description</span>
              <input placeholder="What does this agent handle?" value={description} onChange={(e) => setDescription(e.target.value)} className={field} />
            </label>
            <label className="space-y-1 md:col-span-2">
              <span className="text-xs font-semibold text-foreground">System instructions</span>
              <textarea rows={3} placeholder="Guide how this agent behaves and formats outputs…" value={systemPrompt} onChange={(e) => setSystemPrompt(e.target.value)} className={field} />
            </label>
          </div>

          <div className="space-y-2.5">
            <span className="text-xs font-semibold block text-foreground">Tools &amp; capabilities</span>
            {availableTools.length > 0 && (
              <div className="flex flex-wrap gap-2">
                {availableTools.map((tool) => (
                  <label key={tool.name} className="inline-flex items-center gap-1.5 rounded-md border border-border bg-secondary/60 px-2.5 py-1 text-xs cursor-pointer hover:bg-secondary">
                    <input type="checkbox" checked={selectedTools.includes(tool.name)} onChange={() => toggleTool(tool.name)} className="accent-primary" />
                    <span className="font-mono text-[11px]">{tool.name}</span>
                  </label>
                ))}
              </div>
            )}
            <div className="flex flex-wrap items-center gap-2">
              <input
                type="text"
                aria-label="Add tool capability"
                placeholder="Add tool/capability (e.g. file_read)"
                value={customTool}
                onChange={(e) => setCustomTool(e.target.value)}
                onKeyDown={(e) => { if (e.key === 'Enter') { e.preventDefault(); addCustomTool(); } }}
                className="h-8 w-64 rounded-md border border-input bg-background px-2.5 text-xs focus:outline-none focus:border-primary focus:ring-2 focus:ring-primary/20"
              />
              <button type="button" onClick={addCustomTool} className="h-8 rounded-md border border-border bg-card px-3 text-xs font-medium hover:bg-secondary">
                Add tool
              </button>
            </div>
            {selectedTools.length > 0 && (
              <div className="flex flex-wrap gap-1.5">
                {selectedTools.map((tool) => (
                  <span key={tool} className="inline-flex items-center gap-1 rounded-md bg-accent border border-border px-2 py-0.5 text-xs font-medium text-accent-foreground">
                    {tool}
                    <button type="button" onClick={() => toggleTool(tool)} aria-label={`Remove ${tool}`} className="hover:text-foreground">×</button>
                  </span>
                ))}
              </div>
            )}
          </div>

          <div className="flex items-center gap-2 pt-3 border-t border-border">
            <button type="submit" disabled={saving} className="inline-flex items-center gap-1.5 rounded-md bg-primary px-4 py-2 text-xs font-medium text-primary-foreground hover:bg-primary-hover disabled:opacity-50">
              {saving && <Loader2 size={13} className="animate-spin" />}
              Save &amp; publish agent
            </button>
            <button type="button" onClick={() => setShowForm(false)} className="rounded-md border border-border bg-card px-4 py-2 text-xs font-medium hover:bg-secondary">
              Cancel
            </button>
          </div>
        </form>
      )}

      <div className="bg-card border border-border rounded-md overflow-hidden flex flex-col">
        <div className="px-5 py-3 border-b border-border flex items-center gap-3 bg-secondary/45">
          <div className="relative flex-1 max-w-md">
            <Search className="absolute left-2.5 top-2 text-muted-foreground" size={14} />
            <input
              type="text"
              placeholder="Filter by name, role, provider, or ID..."
              value={search}
              onChange={(e) => setSearch(e.target.value)}
              className="h-8 w-full bg-card border border-input rounded-md pl-8 pr-3 text-xs text-foreground placeholder:text-muted-foreground focus:outline-none focus:border-primary focus:ring-2 focus:ring-primary/20"
            />
          </div>
        </div>

        {filtered.length === 0 ? (
          <EmptyState
            icon={<Users size={20} />}
            title={search ? 'No agents match your search' : 'No registered agents yet'}
            description={
              search
                ? 'Try a different filter.'
                : canManage
                  ? 'Click "Create agent" above to configure an agent, select its model, and assign tools.'
                  : 'Agents appear here after a builder or owner publishes one.'
            }
          />
        ) : (
          <div className="overflow-x-auto">
            <table className="w-full text-left border-collapse">
              <thead>
                <tr className="bg-muted/40 border-b border-border text-[11px] text-muted-foreground uppercase tracking-wider font-semibold">
                  <th className="px-4 py-2.5">Agent</th>
                  <th className="px-4 py-2.5">Role</th>
                  <th className="px-4 py-2.5">Model Source</th>
                  <th className="px-4 py-2.5">Tools</th>
                  {canManage && <th className="px-4 py-2.5 text-right">Actions</th>}
                </tr>
              </thead>
              <tbody className="divide-y divide-border text-sm">
                {filtered.map((agent) => {
                  const tools = agentTools(agent);
                  return (
                    <tr key={agent.id} className="hover:bg-secondary/45 transition-colors">
                      <td className="px-4 py-3.5">
                        <div className="flex flex-col">
                          <span className="font-semibold text-foreground">{agent.name || '—'}</span>
                          <span className="text-[11px] text-muted-foreground font-mono">{agent.id}</span>
                        </div>
                      </td>
                      <td className="px-4 py-3.5">
                        <div className="inline-flex items-center gap-1.5 text-xs font-medium text-foreground">
                          <Shield size={13} className="text-info-text" />
                          <span>{agent.role || '—'}</span>
                        </div>
                      </td>
                      <td className="px-4 py-3.5">
                        <div className="inline-flex items-center gap-1.5 text-xs text-foreground">
                          <Cpu size={13} className="text-primary" />
                          <span className="font-mono text-[11px]">
                            {agent.provider ? `${agent.provider}${agent.model ? ` / ${agent.model}` : ''}` : '—'}
                          </span>
                        </div>
                      </td>
                      <td className="px-4 py-3.5">
                        <div className="flex flex-wrap gap-1">
                          {tools.length > 0 ? (
                            tools.map((cap) => (
                              <span
                                key={cap}
                                className="px-2 py-0.5 bg-secondary text-[10px] font-mono rounded-md border border-border text-foreground"
                              >
                                {cap}
                              </span>
                            ))
                          ) : (
                            <span className="text-[11px] text-muted-foreground">Generic (no tools)</span>
                          )}
                        </div>
                      </td>
                      {canManage && (
                        <td className="px-4 py-3.5 text-right">
                          <button
                            type="button"
                            onClick={() => openEdit(agent)}
                            className="inline-flex items-center gap-1.5 rounded-md border border-border bg-card px-2.5 py-1 text-xs font-medium hover:bg-secondary transition-colors"
                          >
                            <Pencil size={12} /> Configure
                          </button>
                        </td>
                      )}
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        )}
      </div>
    </div>
  );
}
