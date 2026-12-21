import { useEffect, useState, type FormEvent } from 'react';
import { Shield, Cpu, Search, Users, Loader2, Plus, X, CheckCircle2, AlertCircle, Pencil } from 'lucide-react';
import { useWorkflowStore } from '@/store/useWorkflowStore';
import api from '@/api/client';
import type { Agent } from '@/types';

interface ToolAction {
  name: string;
  description?: string;
}

const ROLES = ['EXECUTOR', 'RESEARCHER', 'PLANNER', 'REVIEWER', 'EVALUATOR'] as const;
const field = 'w-full rounded-md border border-border bg-background px-3 py-1.5 text-sm focus:outline-none focus:ring-1 focus:ring-primary';

function agentTools(agent: Agent): string[] {
  if (Array.isArray(agent.tools) && agent.tools.length > 0) return agent.tools;
  const caps = agent.config?.capabilities;
  return Array.isArray(caps) ? caps.filter((c): c is string => typeof c === 'string') : [];
}

export default function AgentsPage() {
  const { agents, fetchAgents, providers, fetchProviders } = useWorkflowStore();
  const [search, setSearch] = useState('');
  const [sessionRole, setSessionRole] = useState('');
  const [availableTools, setAvailableTools] = useState<ToolAction[]>([]);
  const [showForm, setShowForm] = useState(false);

  // Form state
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
      <div className="p-6 max-w-[1600px] mx-auto flex justify-center items-center h-[50vh]">
        <Loader2 className="animate-spin h-8 w-8 text-primary" />
      </div>
    );
  }

  if (agents.error) {
    return (
      <div className="p-6 max-w-[1600px] mx-auto">
        <div className="bg-red-500/10 border border-red-500/20 text-red-500 p-4 rounded-lg">
          <h2 className="font-bold mb-1">Failed to Load Agents</h2>
          <p className="text-sm font-mono">{agents.error}</p>
          <button onClick={fetchAgents} className="mt-3 text-xs font-medium text-red-600 hover:underline">
            Retry →
          </button>
        </div>
      </div>
    );
  }

  return (
    <div className="p-6 max-w-[1600px] mx-auto space-y-6">
      <div className="flex flex-wrap items-center justify-between gap-3 mb-4">
        <div>
          <h1 className="text-xl font-bold text-foreground">Agent Registry</h1>
          <p className="text-sm text-muted-foreground">
            Create, configure, and publish specialized agents with selected models and tools.
          </p>
        </div>
        <div className="flex items-center gap-3">
          <div className="text-xs text-muted-foreground bg-secondary px-3 py-1 rounded border border-border">
            {agents.data.length} registered
          </div>
          {canManage && (
            <button
              type="button"
              onClick={() => { resetForm(); setFormSuccess(''); setShowForm((v) => !v); }}
              className="inline-flex items-center gap-1.5 rounded-md bg-primary px-3 py-1.5 text-xs font-medium text-primary-foreground hover:opacity-90"
            >
              <Plus size={14} /> Create agent
            </button>
          )}
        </div>
      </div>

      {sessionRole && !canManage && (
        <p role="note" className="rounded border border-border bg-muted/40 px-3 py-2 text-xs text-muted-foreground">
          Read-only view: creating or configuring agents requires the builder or owner role.
        </p>
      )}

      {formSuccess && (
        <div role="status" className="rounded-lg border border-emerald-500/30 bg-emerald-500/10 px-4 py-2.5 text-xs text-emerald-700 dark:text-emerald-300 flex items-center gap-2">
          <CheckCircle2 size={14} /> {formSuccess}
        </div>
      )}

      {showForm && canManage && (
        <form onSubmit={submitAgent} className="rounded-lg border border-border bg-card p-5 space-y-4 shadow-sm">
          <div className="flex items-center justify-between">
            <h2 className="text-sm font-semibold">Configure &amp; publish agent</h2>
            <button type="button" onClick={() => setShowForm(false)} className="p-1 rounded hover:bg-secondary text-muted-foreground" aria-label="Close agent form">
              <X size={16} />
            </button>
          </div>
          {formError && (
            <div role="alert" className="rounded border border-red-500/30 bg-red-500/10 px-3 py-2 text-xs text-red-600 flex items-center gap-2">
              <AlertCircle size={14} /> {formError}
            </div>
          )}
          <div className="grid grid-cols-1 md:grid-cols-2 gap-4">
            <label className="space-y-1">
              <span className="text-xs font-semibold">Agent ID</span>
              <input required pattern="[a-zA-Z0-9][a-zA-Z0-9_.-]*" placeholder="e.g. ops-analyst" value={agentId} onChange={(e) => setAgentId(e.target.value)} className={field} />
            </label>
            <label className="space-y-1">
              <span className="text-xs font-semibold">Display name</span>
              <input required placeholder="e.g. Operations Analyst" value={name} onChange={(e) => setName(e.target.value)} className={field} />
            </label>
            <label className="space-y-1">
              <span className="text-xs font-semibold">Role</span>
              <select value={role} onChange={(e) => setRole(e.target.value)} className={field}>
                {ROLES.map((r) => <option key={r} value={r}>{r}</option>)}
              </select>
            </label>
            <label className="space-y-1">
              <span className="text-xs font-semibold">Credential scope (optional)</span>
              <input placeholder="e.g. ops_team" value={credentialScope} onChange={(e) => setCredentialScope(e.target.value)} className={field} />
            </label>
            <label className="space-y-1">
              <span className="text-xs font-semibold">Provider</span>
              <select value={provider} onChange={(e) => { setProvider(e.target.value); setModel(''); }} className={field}>
                <option value="">None (routed at runtime)</option>
                {providers.data.map((p) => <option key={p.name} value={p.name}>{p.name}</option>)}
                {provider && !providers.data.some((p) => p.name === provider) && <option value={provider}>{provider}</option>}
              </select>
            </label>
            <label className="space-y-1">
              <span className="text-xs font-semibold">Model</span>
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
              <span className="text-xs font-semibold">Description</span>
              <input placeholder="What does this agent handle?" value={description} onChange={(e) => setDescription(e.target.value)} className={field} />
            </label>
            <label className="space-y-1 md:col-span-2">
              <span className="text-xs font-semibold">System instructions</span>
              <textarea rows={3} placeholder="Guide how this agent behaves and formats outputs…" value={systemPrompt} onChange={(e) => setSystemPrompt(e.target.value)} className={field} />
            </label>
          </div>

          <div className="space-y-2">
            <span className="text-xs font-semibold block">Tools &amp; capabilities</span>
            {availableTools.length > 0 && (
              <div className="flex flex-wrap gap-2">
                {availableTools.map((tool) => (
                  <label key={tool.name} className="inline-flex items-center gap-1.5 rounded border border-border bg-secondary/40 px-2.5 py-1 text-xs cursor-pointer">
                    <input type="checkbox" checked={selectedTools.includes(tool.name)} onChange={() => toggleTool(tool.name)} className="accent-primary" />
                    <span>{tool.name}</span>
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
                className="h-8 w-64 rounded-md border border-border bg-background px-2.5 text-xs"
              />
              <button type="button" onClick={addCustomTool} className="h-8 rounded-md border border-border px-3 text-xs hover:bg-secondary">
                Add tool
              </button>
            </div>
            {selectedTools.length > 0 && (
              <div className="flex flex-wrap gap-1.5">
                {selectedTools.map((tool) => (
                  <span key={tool} className="inline-flex items-center gap-1 rounded bg-primary/10 border border-primary/20 px-2 py-0.5 text-xs text-primary">
                    {tool}
                    <button type="button" onClick={() => toggleTool(tool)} aria-label={`Remove ${tool}`} className="hover:text-foreground">×</button>
                  </span>
                ))}
              </div>
            )}
          </div>

          <div className="flex items-center gap-2 pt-2 border-t border-border">
            <button type="submit" disabled={saving} className="inline-flex items-center gap-1.5 rounded-md bg-primary px-4 py-2 text-xs font-medium text-primary-foreground hover:opacity-90 disabled:opacity-50">
              {saving && <Loader2 size={13} className="animate-spin" />}
              Save &amp; publish agent
            </button>
            <button type="button" onClick={() => setShowForm(false)} className="rounded-md border border-border px-4 py-2 text-xs hover:bg-secondary">
              Cancel
            </button>
          </div>
        </form>
      )}

      <div className="bg-card border border-border rounded-lg shadow-sm overflow-hidden flex flex-col">
        <div className="p-3 border-b border-border flex items-center gap-3 bg-muted/20">
          <div className="relative flex-1 max-w-md">
            <Search className="absolute left-2.5 top-2 text-muted-foreground" size={14} />
            <input
              type="text"
              placeholder="Filter by name, role, provider, or ID..."
              value={search}
              onChange={(e) => setSearch(e.target.value)}
              className="h-8 w-full bg-background border border-border rounded-md pl-8 pr-3 text-xs focus:outline-none focus:ring-1 focus:ring-primary transition-colors"
            />
          </div>
        </div>

        {filtered.length === 0 ? (
          <div className="py-20 text-center">
            <Users size={48} className="mx-auto text-muted-foreground opacity-20 mb-4" />
            <p className="text-muted-foreground text-sm">
              {search ? 'No agents match your search.' : 'No registered agents found in the registry.'}
            </p>
            {!search && (
              <p className="text-xs text-muted-foreground mt-2">
                {canManage
                  ? 'Click "Create agent" above to configure an agent, select its model, and assign tools.'
                  : 'Agents appear here after a builder or owner publishes one.'}
              </p>
            )}
          </div>
        ) : (
          <div className="overflow-x-auto">
            <table className="w-full text-left border-collapse">
              <thead>
                <tr className="bg-muted/50 border-b border-border text-[11px] text-muted-foreground uppercase tracking-wider font-bold">
                  <th className="px-4 py-3">Agent Name / ID</th>
                  <th className="px-4 py-3">Role</th>
                  <th className="px-4 py-3">Intelligence Source</th>
                  <th className="px-4 py-3">Tools</th>
                  {canManage && <th className="px-4 py-3 text-right">Actions</th>}
                </tr>
              </thead>
              <tbody className="divide-y divide-border text-sm font-medium">
                {filtered.map((agent) => {
                  const tools = agentTools(agent);
                  return (
                    <tr key={agent.id} className="hover:bg-secondary/20 transition-colors">
                      <td className="px-4 py-4">
                        <div className="flex flex-col">
                          <span className="text-foreground">{agent.name || '—'}</span>
                          <span className="text-[10px] text-muted-foreground font-mono">{agent.id}</span>
                        </div>
                      </td>
                      <td className="px-4 py-4">
                        <div className="flex items-center gap-2">
                          <Shield size={14} className="text-blue-500" />
                          <span className="text-xs">{agent.role || '—'}</span>
                        </div>
                      </td>
                      <td className="px-4 py-4">
                        <div className="flex items-center gap-2">
                          <Cpu size={14} className="text-purple-500" />
                          <span className="text-xs">
                            {agent.provider ? `${agent.provider}${agent.model ? ` (${agent.model})` : ''}` : '—'}
                          </span>
                        </div>
                      </td>
                      <td className="px-4 py-4">
                        <div className="flex flex-wrap gap-1">
                          {tools.length > 0 ? (
                            tools.map((cap) => (
                              <span
                                key={cap}
                                className="px-1.5 py-0.5 bg-secondary text-[10px] rounded border border-border text-muted-foreground"
                              >
                                {cap}
                              </span>
                            ))
                          ) : (
                            <span className="text-[10px] text-muted-foreground italic">Generic (no tools)</span>
                          )}
                        </div>
                      </td>
                      {canManage && (
                        <td className="px-4 py-4 text-right">
                          <button
                            type="button"
                            onClick={() => openEdit(agent)}
                            className="inline-flex items-center gap-1 rounded border border-border px-2.5 py-1 text-xs hover:bg-secondary"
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
