import { useMemo, useState } from 'react';
import { Settings2, AlertTriangle, Link2, FileText, ShieldCheck, X } from 'lucide-react';
import type { Edge, Node } from '@xyflow/react';
import { cn } from '@/lib/utils';
import { canConnect, isBoundAgentId, parseJsonObject } from '@/lib/workflowGraph';
import type { Agent, Provider } from '@/types';

export type InspectorTab = 'config' | 'prompt' | 'result' | 'advanced';

interface TaskInspectorProps {
  selectedNode: Node;
  allNodes: Node[];
  edges: Edge[];
  agents: Agent[];
  providers: Provider[];
  activeTab: InspectorTab;
  onTabChange: (tab: InspectorTab) => void;
  selectedTaskResult: unknown;
  canEdit: boolean;
  onClose: () => void;
  onBeginEdit: () => void;
  onUpdateData: (nodeId: string, patch: Record<string, unknown>, recordHistory?: boolean) => void;
  onCommitEdit: () => void;
  onToggleDependency: (sourceId: string, targetId: string, connect: boolean) => void;
  onDeleteTask: (nodeId: string) => void;
}

const fieldClass = 'w-full bg-background border border-input rounded-md px-2.5 py-1.5 text-sm text-foreground focus:outline-none focus:border-primary focus:ring-2 focus:ring-primary/20 disabled:opacity-70 disabled:bg-muted/40 disabled:cursor-not-allowed';

export function TaskInspector({
  selectedNode,
  allNodes,
  edges,
  agents,
  providers,
  activeTab,
  onTabChange,
  selectedTaskResult,
  canEdit,
  onClose,
  onBeginEdit,
  onUpdateData,
  onCommitEdit,
  onToggleDependency,
  onDeleteTask,
}: TaskInspectorProps) {
  const data = selectedNode.data as Record<string, unknown>;
  const boundAgentId = isBoundAgentId(data.agentId) ? data.agentId : '';
  const boundAgent = useMemo(
    () => (boundAgentId ? agents.find((a) => a.id === boundAgentId) : undefined),
    [agents, boundAgentId],
  );
  const executionMode: 'agent' | 'custom' = boundAgentId ? 'agent' : 'custom';
  const hasLegacyOverride = Boolean(data.hasLegacyAgentOverride);

  const effectiveProvider = boundAgentId
    ? (boundAgent?.provider || String(data.provider ?? ''))
    : String(data.provider ?? '');
  const effectiveModel = boundAgentId
    ? (boundAgent?.model || String(data.model ?? ''))
    : String(data.model ?? '');
  const effectiveSystemPrompt = boundAgentId
    ? (boundAgent?.systemPrompt || String(data.systemPrompt ?? ''))
    : String(data.systemPrompt ?? '');

  const currentConfig = useMemo(() => {
    const raw = data.config;
    return raw && typeof raw === 'object' && !Array.isArray(raw) ? (raw as Record<string, unknown>) : {};
  }, [data.config]);

  const inputTextValue = typeof data.inputText === 'string'
    ? data.inputText
    : Object.keys(currentConfig).length > 0
      ? JSON.stringify(currentConfig, null, 2)
      : '';

  const [inputJsonError, setInputJsonError] = useState<string | null>(null);
  const [optionsJsonError, setOptionsJsonError] = useState<string | null>(null);

  const isFileCreate = String(data.label ?? '').trim() === 'file.create' ||
    (typeof currentConfig.name === 'string' && ('content' in currentConfig || 'mediaType' in currentConfig));

  const incomingIds = useMemo(
    () => new Set(edges.filter((e) => e.target === selectedNode.id).map((e) => e.source)),
    [edges, selectedNode.id],
  );

  const candidateParents = useMemo(
    () => allNodes.filter((n) => n.id !== selectedNode.id),
    [allNodes, selectedNode.id],
  );

  const patchConfigField = (key: string, value: unknown, recordHistory = false) => {
    let base: Record<string, unknown> = currentConfig;
    if (typeof data.inputText === 'string') {
      try {
        base = parseJsonObject(data.inputText, 'Task input') ?? {};
      } catch {
        setInputJsonError('Fix invalid Task input JSON before editing typed fields.');
        return;
      }
    }
    const next = { ...base };
    if (value === undefined || value === '') delete next[key];
    else next[key] = value;
    setInputJsonError(null);
    onUpdateData(selectedNode.id, { config: next, inputText: undefined }, recordHistory);
  };

  const handleModeChange = (nextMode: 'agent' | 'custom') => {
    if (!canEdit || nextMode === executionMode) return;
    if (nextMode === 'custom') {
      onUpdateData(selectedNode.id, {
        agentId: '',
        provider: effectiveProvider,
        model: effectiveModel,
        systemPrompt: '',
        hasLegacyAgentOverride: false,
      }, true);
    } else {
      const firstAgent = agents.find((a) => !a.id.startsWith('generated-'));
      if (firstAgent) {
        onUpdateData(selectedNode.id, {
          agentId: firstAgent.id,
          provider: firstAgent.provider || '',
          model: firstAgent.model || '',
          systemPrompt: firstAgent.systemPrompt || '',
          hasLegacyAgentOverride: false,
        }, true);
      }
    }
  };

  const providerOptions = providers.some((p) => p.name === effectiveProvider) || !effectiveProvider
    ? providers
    : [...providers, { name: effectiveProvider, models: effectiveModel ? [effectiveModel] : [] }];

  const modelOptions = (() => {
    const found = providerOptions.find((p) => p.name === effectiveProvider)?.models ?? [];
    if (effectiveModel && !found.includes(effectiveModel)) return [effectiveModel, ...found];
    return found;
  })();

  const tabItems: Array<{ id: InspectorTab; label: string }> = [
    { id: 'config', label: 'General' },
    { id: 'prompt', label: 'Prompt' },
    { id: 'result', label: 'Result' },
    { id: 'advanced', label: 'Advanced' },
  ];

  return (
    <aside
      aria-label="Task Configuration"
      className="fixed inset-y-0 right-0 w-full max-w-[380px] lg:static lg:w-[380px] border-l border-border bg-card flex flex-col shadow-xl z-40 lg:z-20 shrink-0"
    >
      <div className="h-12 border-b border-border flex items-center justify-between px-4 shrink-0 bg-muted/30">
        <h2 className="font-semibold text-sm flex items-center gap-2 text-foreground">
          <Settings2 size={16} className="text-muted-foreground" />
          Task Configuration
        </h2>
        <button
          type="button"
          onClick={onClose}
          aria-label="Close task inspector"
          className="text-muted-foreground hover:text-foreground p-1.5 rounded hover:bg-secondary transition-colors"
        >
          <X size={15} />
        </button>
      </div>

      <div className="flex border-b border-border px-2 pt-2 gap-1 bg-muted/10 shrink-0" aria-label="Inspector sections">
        {tabItems.map((tab) => (
          <button
            key={tab.id}
            type="button"
            aria-pressed={activeTab === tab.id}
            onClick={() => onTabChange(tab.id)}
            className={cn(
              'px-3 py-1.5 text-xs font-medium border-b-2 transition-colors',
              activeTab === tab.id
                ? 'border-primary text-foreground'
                : 'border-transparent text-muted-foreground hover:text-foreground',
            )}
          >
            {tab.label}
          </button>
        ))}
      </div>

      <div className="flex-1 overflow-y-auto p-4 space-y-5 text-sm">
        {activeTab === 'config' && (
          <>
            <div className="space-y-1.5">
              <label htmlFor="task-name-input" className="text-xs font-semibold text-foreground block">
                Task Name
              </label>
              <input
                id="task-name-input"
                disabled={!canEdit}
                value={String(data.label ?? '')}
                onFocus={onBeginEdit}
                onChange={(e) => onUpdateData(selectedNode.id, { label: e.target.value })}
                onBlur={onCommitEdit}
                className={fieldClass}
              />
            </div>

            <div className="space-y-1.5">
              <label htmlFor="task-desc-input" className="text-xs font-semibold text-foreground block">
                Description
              </label>
              <textarea
                id="task-desc-input"
                disabled={!canEdit}
                value={String(data.description ?? '')}
                onFocus={onBeginEdit}
                onChange={(e) => onUpdateData(selectedNode.id, { description: e.target.value })}
                onBlur={onCommitEdit}
                className={cn(fieldClass, 'h-20 resize-none')}
              />
            </div>

            {/* Execution Mode Toggle — Explicit Named-Agent Precedence (UI-02) */}
            <div className="space-y-3 pt-3 border-t border-border">
              <div className="space-y-1.5">
                <span className="text-xs font-semibold text-foreground block">Execution Binding</span>
                <div className="grid grid-cols-2 rounded-md border border-border bg-secondary/40 p-0.5 text-[11px]">
                  <button
                    type="button"
                    aria-pressed={executionMode === 'agent'}
                    disabled={!canEdit || !agents.some((a) => !a.id.startsWith('generated-'))}
                    onClick={() => handleModeChange('agent')}
                    className={cn(
                      'rounded-sm px-2 py-1.5 font-medium transition-colors disabled:opacity-50',
                      executionMode === 'agent'
                        ? 'bg-card text-foreground shadow-xs border border-border'
                        : 'text-muted-foreground hover:text-foreground',
                    )}
                  >
                    Use saved agent
                  </button>
                  <button
                    type="button"
                    aria-pressed={executionMode === 'custom'}
                    disabled={!canEdit}
                    onClick={() => handleModeChange('custom')}
                    className={cn(
                      'rounded-sm px-2 py-1.5 font-medium transition-colors disabled:opacity-50',
                      executionMode === 'custom'
                        ? 'bg-card text-foreground shadow-xs border border-border'
                        : 'text-muted-foreground hover:text-foreground',
                    )}
                  >
                    Use task provider/model
                  </button>
                </div>
              </div>

              <div className="space-y-1.5">
                <label className="text-xs font-semibold text-foreground block" htmlFor="task-agent-select">
                  Agent (optional)
                </label>
                <select
                  id="task-agent-select"
                  disabled={!canEdit}
                  value={boundAgentId}
                  onChange={(e) => {
                    const chosenId = e.target.value;
                    const found = agents.find((a) => a.id === chosenId);
                    if (found) {
                      onUpdateData(selectedNode.id, {
                        agentId: found.id,
                        provider: found.provider || '',
                        model: found.model || '',
                        systemPrompt: found.systemPrompt || '',
                        hasLegacyAgentOverride: false,
                      }, true);
                    } else {
                      onUpdateData(selectedNode.id, {
                        agentId: '',
                        hasLegacyAgentOverride: false,
                      }, true);
                    }
                  }}
                  className={fieldClass}
                >
                  <option value="">None (use custom provider/model)</option>
                  {agents
                    .filter((a) => !a.id.startsWith('generated-'))
                    .map((a) => (
                      <option key={a.id} value={a.id}>
                        {a.name || a.id}{a.provider ? ` · ${a.provider}/${a.model}` : ''}
                      </option>
                    ))}
                </select>
              </div>

              {boundAgentId && (
                <div role="note" className={`rounded-md border px-3 py-2 text-[11px] space-y-1 ${boundAgent ? 'border-info-border bg-info-bg/60 text-info-text' : 'border-warning-border bg-warning-bg text-warning-text'}`}>
                  <div className="font-semibold flex items-center gap-1.5">
                    <ShieldCheck size={12} /> {boundAgent ? <>Effective config from saved agent: <span className="font-mono">{boundAgentId}</span></> : <>Saved agent <span className="font-mono">{boundAgentId}</span> not found in registry</>}
                  </div>
                  <p className="text-foreground/80">
                    {boundAgent
                      ? 'The runtime resolves this saved agent first. Provider and model below are read-only; switch to "Use task provider/model" to clear the binding and override them.'
                      : 'The runtime resolves this agent ID from the catalog before task-level fields. Verify it exists or switch to "Use task provider/model" to clear the binding.'}
                  </p>
                </div>
              )}

              {boundAgentId && hasLegacyOverride && (
                <div role="alert" className="rounded-md border border-warning-border bg-warning-bg px-3 py-2 text-[11px] text-warning-text flex items-start gap-2">
                  <AlertTriangle size={13} className="shrink-0 mt-0.5" />
                  <span>
                    This saved task had both an agent binding and task-level provider/model fields. The runtime executes with the saved agent; saving will clear the inactive override fields.
                  </span>
                </div>
              )}

              <div className="space-y-1.5">
                <label className="text-xs font-semibold text-foreground block" htmlFor="task-provider-select">
                  Provider
                </label>
                <select
                  id="task-provider-select"
                  disabled={!canEdit || Boolean(boundAgentId)}
                  value={effectiveProvider}
                  onChange={(e) => onUpdateData(selectedNode.id, { provider: e.target.value, model: '' }, true)}
                  className={fieldClass}
                >
                  <option value="">Select Provider</option>
                  {providerOptions.map((p) => (
                    <option key={p.name} value={p.name}>{p.name}</option>
                  ))}
                </select>
              </div>

              {!!effectiveProvider && (
                <div className="space-y-1.5">
                  <label className="text-xs font-semibold text-foreground block" htmlFor="task-model-select">
                    Model
                  </label>
                  <select
                    id="task-model-select"
                    disabled={!canEdit || Boolean(boundAgentId)}
                    value={effectiveModel}
                    onChange={(e) => onUpdateData(selectedNode.id, { model: e.target.value }, true)}
                    className={fieldClass}
                  >
                    <option value="">Default for Provider</option>
                    {modelOptions.map((m) => (
                      <option key={m} value={m}>{m}</option>
                    ))}
                  </select>
                </div>
              )}
            </div>

            {/* Typed Task Input section (UI-20) */}
            {isFileCreate && (
              <div className="space-y-2.5 pt-3 border-t border-border">
                <div className="flex items-center gap-1.5 text-xs font-semibold text-foreground">
                  <FileText size={13} className="text-primary" /> File Creation Input
                </div>
                <label className="block space-y-1 text-xs">
                  <span className="font-medium text-foreground">File name</span>
                  <input
                    disabled={!canEdit}
                    value={String(currentConfig.name ?? '')}
                    onFocus={onBeginEdit}
                    onChange={(e) => patchConfigField('name', e.target.value)}
                    onBlur={onCommitEdit}
                    placeholder="report.txt"
                    className={fieldClass}
                  />
                </label>
                <label className="block space-y-1 text-xs">
                  <span className="font-medium text-foreground">Media type</span>
                  <input
                    disabled={!canEdit}
                    value={String(currentConfig.mediaType ?? '')}
                    onFocus={onBeginEdit}
                    onChange={(e) => patchConfigField('mediaType', e.target.value)}
                    onBlur={onCommitEdit}
                    placeholder="text/plain"
                    className={fieldClass}
                  />
                </label>
                <label className="block space-y-1 text-xs">
                  <span className="font-medium text-foreground">Content</span>
                  <textarea
                    disabled={!canEdit}
                    rows={3}
                    value={String(currentConfig.content ?? '')}
                    onFocus={onBeginEdit}
                    onChange={(e) => patchConfigField('content', e.target.value)}
                    onBlur={onCommitEdit}
                    placeholder="File contents…"
                    className={cn(fieldClass, 'font-mono text-xs resize-y')}
                  />
                </label>
              </div>
            )}

            {/* Keyboard & Touch Dependencies Editor (UI-12) */}
            {candidateParents.length > 0 && (
              <div className="space-y-2 pt-3 border-t border-border">
                <div className="flex items-center gap-1.5 text-xs font-semibold text-foreground">
                  <Link2 size={13} className="text-primary" /> Dependencies (runs after)
                </div>
                <div className="space-y-1 max-h-40 overflow-y-auto rounded-md border border-border bg-background/60 p-2">
                  {candidateParents.map((parent) => {
                    const connected = incomingIds.has(parent.id);
                    const allowed = connected || canConnect(parent.id, selectedNode.id, edges);
                    return (
                      <label
                        key={parent.id}
                        className={cn(
                          'flex items-center gap-2 rounded px-2 py-1 text-xs',
                          allowed && canEdit ? 'hover:bg-secondary/60 cursor-pointer' : 'opacity-50 cursor-not-allowed',
                        )}
                      >
                        <input
                          type="checkbox"
                          checked={connected}
                          disabled={!canEdit || !allowed}
                          onChange={(e) => onToggleDependency(parent.id, selectedNode.id, e.target.checked)}
                          className="h-3.5 w-3.5 accent-primary"
                        />
                        <span className="truncate font-medium text-foreground">{String((parent.data as Record<string, unknown>).label ?? parent.id)}</span>
                        <span className="font-mono text-[10px] text-muted-foreground ml-auto truncate max-w-[90px]">{parent.id}</span>
                      </label>
                    );
                  })}
                </div>
              </div>
            )}
          </>
        )}

        {activeTab === 'prompt' && (
          <div className="space-y-4">
            <div className="space-y-1.5">
              <label className="text-xs font-semibold text-foreground block" htmlFor="task-prompt-input">
                Task Prompt
              </label>
              <p className="text-[11px] text-muted-foreground">
                What should this task produce? No JSON needed.
              </p>
              <textarea
                id="task-prompt-input"
                disabled={!canEdit}
                value={String(currentConfig.prompt ?? '')}
                onFocus={onBeginEdit}
                onChange={(e) => patchConfigField('prompt', e.target.value)}
                onBlur={onCommitEdit}
                className={cn(fieldClass, 'text-xs h-32 resize-y')}
                placeholder="Summarize the latest sales metrics and highlight risks…"
              />
            </div>
            <div className="space-y-1.5">
              <label className="text-xs font-semibold text-foreground block" htmlFor="task-system-prompt">
                System Prompt
              </label>
              <p className="text-[11px] text-muted-foreground">
                {boundAgentId
                  ? `Owned by saved agent "${boundAgentId}". Switch to "Use task provider/model" to customize.`
                  : 'Optional instructions sent as the system message before task execution.'}
              </p>
              <textarea
                id="task-system-prompt"
                disabled={!canEdit || Boolean(boundAgentId)}
                value={effectiveSystemPrompt}
                onFocus={onBeginEdit}
                onChange={(e) => onUpdateData(selectedNode.id, { systemPrompt: e.target.value })}
                onBlur={onCommitEdit}
                className={cn(fieldClass, 'bg-secondary/30 font-mono text-xs h-36 resize-y')}
                placeholder="You are an expert orchestration agent tasked with..."
              />
            </div>
          </div>
        )}

        {activeTab === 'result' && (
          <div className="space-y-4">
            <div className="space-y-1.5">
              <span className="text-xs font-semibold text-foreground block">Task Output</span>
              {selectedTaskResult !== null ? (
                <div className="bg-secondary/30 rounded-md p-3 font-mono text-xs border border-border overflow-auto max-h-[400px]">
                  <pre>{JSON.stringify(selectedTaskResult, null, 2)}</pre>
                </div>
              ) : (
                <div className="text-xs text-muted-foreground italic p-4 text-center border border-dashed border-border rounded-md">
                  No result available yet. Execute the workflow to see output.
                </div>
              )}
            </div>
          </div>
        )}

        {activeTab === 'advanced' && (
          <div className="space-y-4">
            <div className="space-y-1.5">
              <span className="text-xs font-semibold text-foreground block">Retry Policy</span>
              <div className="grid grid-cols-2 gap-2">
                <div>
                  <label htmlFor="task-max-retries" className="text-[11px] text-muted-foreground block mb-1">Max Retries</label>
                  <input
                    id="task-max-retries"
                    type="number"
                    min={0}
                    max={20}
                    disabled={!canEdit}
                    value={typeof data.maxRetries === 'number' ? data.maxRetries : 3}
                    onFocus={onBeginEdit}
                    onChange={(e) => onUpdateData(selectedNode.id, { maxRetries: parseInt(e.target.value, 10) || 0 })}
                    onBlur={onCommitEdit}
                    className={cn(fieldClass, 'text-xs')}
                  />
                </div>
                <div>
                  <label htmlFor="task-timeout-ms" className="text-[11px] text-muted-foreground block mb-1">Timeout (ms)</label>
                  <input
                    id="task-timeout-ms"
                    type="number"
                    min={0}
                    step={1000}
                    disabled={!canEdit}
                    value={typeof data.timeoutMs === 'number' ? data.timeoutMs : 0}
                    onFocus={onBeginEdit}
                    onChange={(e) => onUpdateData(selectedNode.id, { timeoutMs: Number(e.target.value) || 0 })}
                    onBlur={onCommitEdit}
                    className={cn(fieldClass, 'text-xs')}
                  />
                </div>
              </div>
            </div>

            <label className="flex items-center justify-between gap-3 rounded-md border border-border bg-background px-3 py-2 cursor-pointer">
              <span>
                <span className="block text-xs font-semibold text-foreground">Require Approval</span>
                <span className="block text-[11px] text-muted-foreground">Pause before executing this task.</span>
              </span>
              <input
                type="checkbox"
                disabled={!canEdit}
                checked={Boolean(data.requiresApproval)}
                onChange={(e) => onUpdateData(selectedNode.id, { requiresApproval: e.target.checked }, true)}
                className="h-4 w-4 accent-primary"
              />
            </label>

            <div className="grid grid-cols-2 gap-2">
              <label className="space-y-1">
                <span className="text-xs font-semibold block">Failure Policy</span>
                <select
                  disabled={!canEdit}
                  value={String(data.failurePolicy ?? '')}
                  onChange={(e) => onUpdateData(selectedNode.id, { failurePolicy: e.target.value || undefined }, true)}
                  className={cn(fieldClass, 'text-xs')}
                >
                  <option value="">Workflow default</option>
                  <option value="FAIL_FAST">Fail fast</option>
                  <option value="CONTINUE_ON_FAILURE">Continue on failure</option>
                </select>
              </label>
              <label className="space-y-1">
                <span className="text-xs font-semibold block">Join Mode</span>
                <select
                  disabled={!canEdit}
                  value={String(((data.options as Record<string, unknown> | undefined)?.join) ?? 'all')}
                  onChange={(e) => {
                    const current = { ...((data.options as Record<string, unknown>) ?? {}) };
                    if (e.target.value === 'all') delete current.join;
                    else current.join = e.target.value;
                    const next = Object.keys(current).length > 0 ? current : undefined;
                    onUpdateData(selectedNode.id, { options: next, optionsText: undefined }, true);
                  }}
                  className={cn(fieldClass, 'text-xs')}
                >
                  <option value="all">Wait for all</option>
                  <option value="any">Run on first</option>
                </select>
              </label>
            </div>

            {/* Separate Task Input JSON editor (UI-20) */}
            <div className="space-y-1.5 rounded-md border border-border bg-muted/20 p-3">
              <label htmlFor="task-input-json" className="text-xs font-semibold text-foreground block">
                Task Input (JSON object)
              </label>
              <textarea
                id="task-input-json"
                disabled={!canEdit}
                className={cn(fieldClass, 'font-mono text-xs')}
                rows={4}
                spellCheck={false}
                placeholder='{"name":"report.txt","content":"Hello"}'
                aria-invalid={Boolean(inputJsonError)}
                aria-describedby={inputJsonError ? 'task-input-json-error' : 'task-input-json-help'}
                value={inputTextValue}
                onFocus={onBeginEdit}
                onChange={(event) => {
                  const raw = event.target.value;
                  try {
                    const parsed = parseJsonObject(raw, 'Task input');
                    setInputJsonError(null);
                    onUpdateData(selectedNode.id, { config: parsed ?? {}, inputText: raw });
                  } catch (err) {
                    setInputJsonError(err instanceof Error ? err.message : 'Invalid JSON object.');
                    onUpdateData(selectedNode.id, { inputText: raw });
                  }
                }}
                onBlur={onCommitEdit}
              />
              {inputJsonError ? (
                <p id="task-input-json-error" role="alert" className="text-[11px] text-danger-text">{inputJsonError}</p>
              ) : (
                <p id="task-input-json-help" className="text-[11px] text-muted-foreground">
                  Worker parameters (e.g. file name, content, connector fields). Unknown keys are preserved losslessly on save.
                </p>
              )}
            </div>

            {/* Execution Options JSON editor */}
            <details className="rounded-md border border-border bg-muted/20 p-3">
              <summary className="cursor-pointer text-xs font-semibold text-foreground">
                Execution Options (JSON object)
              </summary>
              <div className="space-y-1.5 mt-2">
                <label htmlFor="task-options-json" className="sr-only">Execution options JSON</label>
                <textarea
                  id="task-options-json"
                  disabled={!canEdit}
                  className={cn(fieldClass, 'font-mono text-xs')}
                  rows={4}
                  spellCheck={false}
                  placeholder='{"join":"any"}'
                  aria-invalid={Boolean(optionsJsonError)}
                  value={(data.optionsText as string | undefined) ??
                    (data.options ? JSON.stringify(data.options, null, 2) : '')}
                  onFocus={onBeginEdit}
                  onChange={(event) => {
                    const raw = event.target.value;
                    try {
                      parseJsonObject(raw, 'Execution options');
                      setOptionsJsonError(null);
                    } catch (err) {
                      setOptionsJsonError(err instanceof Error ? err.message : 'Invalid JSON object.');
                    }
                    onUpdateData(selectedNode.id, { optionsText: raw });
                  }}
                  onBlur={onCommitEdit}
                />
                {optionsJsonError ? (
                  <p role="alert" className="text-[11px] text-danger-text">{optionsJsonError}</p>
                ) : (
                  <p className="text-[11px] text-muted-foreground">
                    Optional overrides for branch conditions, iteration, context limits, or inline images.
                  </p>
                )}
              </div>
            </details>

            {canEdit && (
              <div className="pt-4">
                <button
                  type="button"
                  onClick={() => onDeleteTask(selectedNode.id)}
                  className="w-full flex items-center justify-center gap-1.5 text-danger-text border border-danger-border bg-danger-bg hover:opacity-90 py-1.5 rounded-md text-xs font-medium transition-opacity"
                >
                  Remove Task Node
                </button>
              </div>
            )}
          </div>
        )}
      </div>
    </aside>
  );
}
