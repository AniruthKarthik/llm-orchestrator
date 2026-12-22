export interface MinimalNode {
  id: string;
  type?: string;
  position: { x: number; y: number };
  data: Record<string, unknown>;
}

export interface MinimalEdge {
  id: string;
  source: string;
  target: string;
  [key: string]: unknown;
}

export interface WorkflowSettings {
  timeoutMs: number;
  failurePolicy?: string;
}

export function canConnect(source: string, target: string, edges: Array<{ source: string; target: string }>): boolean {
  if (!source || !target) return false;
  if (source === target || edges.some((edge) => edge.source === source && edge.target === target)) return false;
  const visited = new Set<string>();
  const pending = [target];
  while (pending.length) {
    const id = pending.pop()!;
    if (id === source) return false;
    if (visited.has(id)) continue;
    visited.add(id);
    for (const edge of edges) {
      if (edge.source === id) pending.push(edge.target);
    }
  }
  return true;
}

export function parseJsonObject(raw: string, label: string): Record<string, unknown> | undefined {
  if (!raw.trim()) return undefined;
  let value: unknown;
  try {
    value = JSON.parse(raw);
  } catch {
    throw new Error(`${label} must be a valid JSON object.`);
  }
  if (!value || typeof value !== 'object' || Array.isArray(value)) {
    throw new Error(`${label} must be a JSON object.`);
  }
  return value as Record<string, unknown>;
}

export function executionOptions(data: Record<string, unknown>): unknown {
  if (typeof data.optionsText !== 'string') return data.options;
  return parseJsonObject(data.optionsText, `Execution options for ${String(data.label ?? 'task')}`);
}

export function resolveTaskInput(data: Record<string, unknown>): Record<string, unknown> {
  const base = (data.config && typeof data.config === 'object' && !Array.isArray(data.config))
    ? { ...(data.config as Record<string, unknown>) }
    : {};
  if (typeof data.inputText !== 'string') return base;
  const parsed = parseJsonObject(data.inputText, `Task input for ${String(data.label ?? 'task')}`);
  return parsed ?? {};
}

export function isBoundAgentId(agentId: unknown): agentId is string {
  return typeof agentId === 'string' && agentId.trim() !== '' && !agentId.startsWith('generated-');
}

export function workflowPayload(
  id: string | undefined,
  name: string,
  description: string,
  settings: WorkflowSettings,
  nodes: MinimalNode[],
  edges: MinimalEdge[],
) {
  const dependencies = new Map<string, string[]>();
  for (const { source, target } of edges) {
    const parents = dependencies.get(target) ?? [];
    if (!parents.includes(source)) parents.push(source);
    dependencies.set(target, parents);
  }
  return {
    id,
    name: name.trim(),
    description,
    timeoutMs: settings.timeoutMs,
    failurePolicy: settings.failurePolicy,
    tasks: nodes.map(({ id: taskId, data }) => {
      const boundAgent = isBoundAgentId(data.agentId) ? data.agentId : undefined;
      return {
        id: taskId,
        name: String(data.label ?? ''),
        description: String(data.description ?? ''),
        input: resolveTaskInput(data),
        dependencies: (dependencies.get(taskId) ?? []).slice().sort(),
        agentId: boundAgent,
        provider: boundAgent ? '' : String(data.provider ?? ''),
        model: boundAgent ? '' : String(data.model ?? ''),
        systemPrompt: boundAgent ? '' : String(data.systemPrompt ?? ''),
        requiresApproval: Boolean(data.requiresApproval),
        outputSchema: data.outputSchema,
        options: executionOptions(data),
        failurePolicy: data.failurePolicy,
        maxRetries: typeof data.maxRetries === 'number' ? data.maxRetries : 0,
        timeoutMs: typeof data.timeoutMs === 'number' ? data.timeoutMs : 0,
      };
    }),
  };
}

function stableSortValue(value: unknown): unknown {
  if (Array.isArray(value)) return value.map(stableSortValue);
  if (value && typeof value === 'object') {
    const out: Record<string, unknown> = {};
    for (const k of Object.keys(value as Record<string, unknown>).sort()) {
      const v = (value as Record<string, unknown>)[k];
      if (v !== undefined) out[k] = stableSortValue(v);
    }
    return out;
  }
  return value;
}

/**
 * Produces a deterministic snapshot string of the editable workflow definition.
 * Excludes live task status, selection, viewport, and callback references so
 * live WebSocket updates never mark a workflow dirty.
 */
export function normalizeGraphSnapshot(
  id: string | undefined,
  name: string,
  description: string,
  settings: WorkflowSettings,
  nodes: MinimalNode[],
  edges: MinimalEdge[],
): string {
  const payload = workflowPayload(id, name, description, settings, nodes, edges);
  payload.tasks.sort((a, b) => a.id.localeCompare(b.id));
  return JSON.stringify(stableSortValue(payload));
}

export function cloneHistoryEntry<N extends MinimalNode, E extends MinimalEdge>(
  nodes: N[],
  edges: E[],
): { nodes: N[]; edges: E[] } {
  return {
    nodes: nodes.map((n) => ({
      ...n,
      position: { ...n.position },
      data: { ...n.data },
    })),
    edges: edges.map((e) => ({ ...e })),
  };
}

export function computeAutoLayout<N extends MinimalNode>(
  nodes: N[],
  edges: Array<{ source: string; target: string }>,
  colSpacing = 376,
  rowSpacing = 170,
): Map<string, { x: number; y: number }> {
  const idSet = new Set(nodes.map((n) => n.id));
  const depsMap = new Map<string, string[]>();
  for (const e of edges) {
    if (idSet.has(e.source) && idSet.has(e.target)) {
      const list = depsMap.get(e.target) ?? [];
      list.push(e.source);
      depsMap.set(e.target, list);
    }
  }
  const levelById = new Map<string, number>();
  const visiting = new Set<string>();
  const getLvl = (nid: string): number => {
    if (levelById.has(nid)) return levelById.get(nid)!;
    if (visiting.has(nid)) return 0;
    visiting.add(nid);
    const deps = depsMap.get(nid) ?? [];
    const lvl = deps.length === 0 ? 0 : 1 + Math.max(...deps.map(getLvl));
    visiting.delete(nid);
    levelById.set(nid, lvl);
    return lvl;
  };
  const rowCounts = new Map<number, number>();
  const sorted = [...nodes].sort((a, b) => getLvl(a.id) - getLvl(b.id) || a.id.localeCompare(b.id));
  const posMap = new Map<string, { x: number; y: number }>();
  for (const n of sorted) {
    const col = getLvl(n.id);
    const row = rowCounts.get(col) ?? 0;
    rowCounts.set(col, row + 1);
    posMap.set(n.id, { x: col * colSpacing + 60, y: row * rowSpacing + 80 });
  }
  return posMap;
}

export function newTaskData(): Record<string, unknown> {
  return {
    label: 'New Task',
    description: '',
    status: 'PENDING',
    config: {},
    agentId: '',
    provider: '',
    model: '',
    systemPrompt: '',
    maxRetries: 3,
    timeoutMs: 30000,
    requiresApproval: false,
  };
}

