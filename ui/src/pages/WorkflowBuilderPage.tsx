import { useState, useCallback, useEffect, useRef } from 'react';
import { useParams, useNavigate, Link } from 'react-router-dom';
import {
  ReactFlow,
  Background,
  Controls,
  Panel,
  useNodesState,
  useEdgesState,
  useReactFlow,
  ReactFlowProvider,
  ConnectionMode,
  addEdge,
  MarkerType,
  BackgroundVariant,
  type Connection,
  type Edge,
  type Node,
} from '@xyflow/react';
import '@xyflow/react/dist/style.css';

import TaskNode from '@/components/builder/TaskNode';
import { Save, Play, Plus, ArrowLeft, Settings2, Loader2, AlertCircle, Terminal, GitBranch, CheckCircle2, ShieldCheck, Package } from 'lucide-react';
import { useWorkflowStore } from '@/store/useWorkflowStore';
import { toast } from '@/store/useToastStore';
import api from '@/api/client';
import { cn } from '@/lib/utils';
import { useWsContext } from '@/context/WsContext';
import type { WsEvent } from '@/hooks/useWebSocket';
import type { Artifact, Workflow } from '@/types';

const nodeTypes = {
  task: TaskNode,
};

interface ExecutionPlan {
  workflowId: string;
  stages: Array<{ level: number; taskIds: string[] }>;
  nodes: Array<{
    id: string;
    name: string;
    status: string;
    attempt: number;
    maxRetries: number;
    provider?: string;
    model?: string;
    requiresApproval?: boolean;
  }>;
  edges: Array<{ id: string; source: string; target: string }>;
}

function canConnect(source: string, target: string, edges: Edge[]) {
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

function executionOptions(data: Node['data']) {
  if (typeof data.optionsText !== 'string') return data.options;
  if (!data.optionsText.trim()) return undefined;
  try {
    const value: unknown = JSON.parse(data.optionsText);
    if (!value || typeof value !== 'object' || Array.isArray(value)) throw new Error();
    return value;
  } catch {
    throw new Error(`Execution options for ${String(data.label)} must be a JSON object.`);
  }
}

function workflowPayload(
  id: string | undefined, name: string, description: string,
  settings: { timeoutMs: number; failurePolicy?: string }, nodes: Node[], edges: Edge[],
) {
  const dependencies = new Map<string, string[]>();
  for (const { source, target } of edges) {
    const parents = dependencies.get(target) ?? [];
    parents.push(source);
    dependencies.set(target, parents);
  }
  return {
    id,
    name: name.trim(),
    description,
    ...settings,
    tasks: nodes.map(({ id, data }) => ({
      id,
      name: data.label as string,
      description: (data.description as string) ?? '',
      input: (data.config as Record<string, unknown>) ?? {},
      dependencies: dependencies.get(id) ?? [],
      agentId: typeof data.agentId === 'string' && data.agentId && !data.agentId.startsWith('generated-') ? data.agentId : undefined,
      provider: (data.provider as string) ?? '',
      model: (data.model as string) ?? '',
      systemPrompt: (data.systemPrompt as string) ?? '',
      requiresApproval: Boolean(data.requiresApproval),
      outputSchema: data.outputSchema,
      options: executionOptions(data),
      failurePolicy: data.failurePolicy,
      maxRetries: (data.maxRetries as number) ?? 0,
      timeoutMs: (data.timeoutMs as number) ?? 0,
    })),
  };
}

function newTaskData() {
  return {
    label: 'New Task',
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

export default function WorkflowBuilderPage() {
  const { id } = useParams();
  return (
    <ReactFlowProvider>
      <WorkflowBuilderPageInner key={id ?? "new"} />
    </ReactFlowProvider>
  );
}

function WorkflowBuilderPageInner() {
  const { id } = useParams();
  const navigate = useNavigate();
  const { providers, fetchProviders, agents, fetchAgents } = useWorkflowStore();
  const { addListener } = useWsContext();

  const [nodes, setNodes, onNodesChange] = useNodesState<Node>([]);
  const [edges, setEdges, onEdgesChange] = useEdgesState<Edge>([]);
  const [selectedNode, setSelectedNode] = useState<Node | null>(null);
  const [isSaving, setIsSaving] = useState(false);
  const [isExecuting, setIsExecuting] = useState(false);
  const [isValidating, setIsValidating] = useState(false);
  const [validationBanner, setValidationBanner] = useState<{ ok: boolean; msg: string } | null>(null);
  const [lastRunId, setLastRunId] = useState<string | null>(null);
  const [showPackageModal, setShowPackageModal] = useState(false);
  const [pkgId, setPkgId] = useState('');
  const [pkgName, setPkgName] = useState('');
  const [pkgDesc, setPkgDesc] = useState('');
  const [pkgPublish, setPkgPublish] = useState(true);
  const [pkgBusy, setPkgBusy] = useState(false);
  const [pkgError, setPkgError] = useState('');
  const [workflowName, setWorkflowName] = useState('Untitled Workflow');
  const [workflowDesc, setWorkflowDesc] = useState('');
  const [activeTab, setActiveTab] = useState<'config' | 'prompt' | 'result' | 'advanced'>('config');
  const [saveError, setSaveError] = useState<string | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const savedWorkflowId = id ?? null;
  const savedDefinition = useRef<string | null>(null);
  const workflowRequest = useRef<AbortController | null>(null);
  const planRequest = useRef<AbortController | null>(null);
  const resultRequest = useRef<AbortController | null>(null);
  const [executionPlan, setExecutionPlan] = useState<ExecutionPlan | null>(null);
  const [planError, setPlanError] = useState<string | null>(null);
  const [selectedTaskResult, setSelectedTaskResult] = useState<unknown>(null);
  const [workflowSettings, setWorkflowSettings] = useState({ timeoutMs: 0, failurePolicy: undefined as string | undefined });

  // Live execution log
  interface ExecLog { type: string; taskId?: string; msg: string; time: string }
  const [execLogs, setExecLogs] = useState<ExecLog[]>([]);
  const [showExecPanel, setShowExecPanel] = useState(false);
  const logsEndRef = useRef<HTMLDivElement>(null);

  const loadExecutionPlan = useCallback(async (wfId: string) => {
    planRequest.current?.abort();
    const request = new AbortController();
    planRequest.current = request;
    setPlanError(null);
    try {
      const { data } = await api.get<ExecutionPlan>(`/workflows/${encodeURIComponent(wfId)}/plan`, { signal: request.signal });
      if (!request.signal.aborted) setExecutionPlan(data);
    } catch (error: unknown) {
      if (request.signal.aborted) return;
      const msg = error instanceof Error ? error.message : 'Failed to load execution plan';
      setPlanError(msg);
      setExecutionPlan(null);
    }
  }, []);

  // Subscribe to WS events for this workflow
  useEffect(() => {
    const currentWfId = savedWorkflowId;
    if (!currentWfId) return;

    const unsubscribe = addListener((e: WsEvent) => {
      if (e.workflowId !== currentWfId) return;

      const time = new Date().toLocaleTimeString();
      let msg = '';

      switch (e.type) {
        case 'WORKFLOW_STARTED':
          resultRequest.current?.abort();
          setSelectedTaskResult(null);
          msg = 'Workflow execution started';
          break;
        case 'WORKFLOW_COMPLETED':
          void loadExecutionPlan(currentWfId);
          msg = '✓ Workflow completed successfully';
          break;
        case 'WORKFLOW_FAILED':
          void loadExecutionPlan(currentWfId);
          msg = `✗ Workflow failed: ${(e.payload?.error as string) ?? 'unknown error'}`;
          break;
        case 'TASK_STARTED':       msg = `Task started: ${e.taskId}`; break;
        case 'TASK_COMPLETED':     msg = `✓ Task completed: ${e.taskId}`; break;
        case 'TASK_SKIPPED':       msg = `Task skipped: ${e.taskId}`; break;
        case 'TASK_CANCELED':      msg = `Task canceled: ${e.taskId}`; break;
        case 'TASK_FAILED': {
          const errMsg = (e.payload?.error as string) ?? 'unknown error';
          msg = `✗ Task failed: ${e.taskId} — ${errMsg}`;
          break;
        }
        case 'TASK_WAITING_FOR_APPROVAL': msg = `⏸ Task waiting for approval: ${e.taskId}`; break;
        default: msg = `${e.type} — task: ${e.taskId ?? 'n/a'}`;
      }

      setExecLogs((prev) => [...prev.slice(-199), { type: e.type, taskId: e.taskId, msg, time }]);

      if (e.taskId) {
        const statusMap: Record<string, string> = {
          TASK_STARTED: 'RUNNING',
          TASK_COMPLETED: 'COMPLETED',
          TASK_FAILED: 'FAILED',
          TASK_SKIPPED: 'SKIPPED',
          TASK_CANCELED: 'CANCELED',
          TASK_WAITING_FOR_APPROVAL: 'WAITING_FOR_APPROVAL',
        };
        const newStatus = statusMap[e.type];
        if (newStatus) {
          setNodes((nds) =>
            nds.map((n) =>
              n.id === e.taskId ? { ...n, data: { ...n.data, status: newStatus } } : n
            )
          );
          setExecutionPlan((plan) => {
            if (!plan) return plan;
            return {
              ...plan,
              nodes: plan.nodes.map((n) =>
                n.id === e.taskId ? { ...n, status: newStatus } : n
              ),
            };
          });
        }
        if (e.type === 'TASK_RETRIED') {
          const attempt = Number(e.payload?.nextAttempt ?? e.payload?.attempt ?? 0);
          setExecutionPlan((plan) => {
            if (!plan) return plan;
            return {
              ...plan,
              nodes: plan.nodes.map((n) =>
                n.id === e.taskId ? { ...n, attempt } : n
              ),
            };
          });
        }
      }

    });

    return unsubscribe;
  }, [savedWorkflowId, addListener, setNodes, loadExecutionPlan]);

  useEffect(() => {
    logsEndRef.current?.scrollIntoView({ behavior: 'smooth' });
  }, [execLogs]);

  const deleteTask = useCallback((id: string) => {
    setNodes((nds) => nds.filter((node) => node.id !== id));
    setEdges((eds) => eds.filter((edge) => edge.source !== id && edge.target !== id));
    setSelectedNode((node) => node?.id === id ? null : node);
  }, [setNodes, setEdges]);

  const onConnect = useCallback((params: Connection) => {
    setEdges((eds) =>
      addEdge(
        {
          ...params,
          type: 'smoothstep',
          animated: true,
          markerEnd: { type: MarkerType.ArrowClosed, color: 'var(--color-primary)' },
          style: { stroke: 'var(--color-primary)', strokeWidth: 2 },
        },
        eds
      )
    );
  }, [setEdges]);

  const { getViewport, screenToFlowPosition } = useReactFlow();

  /** Returns true when a candidate {x,y} position for a 260×120 node
   *  does not overlap any existing node (with 20px padding). */
  const isFreeSpace = useCallback(
    (cx: number, cy: number, currentNodes: Node[]) => {
      const W = 280, H = 140; // node width + padding
      return currentNodes.every((n) => {
        const dx = Math.abs(n.position.x - cx);
        const dy = Math.abs(n.position.y - cy);
        return dx > W || dy > H;
      });
    },
    []
  );

  /** Find the best spawn position that is:
   *  1. Inside the current visible viewport (flow-coordinates)
   *  2. Not overlapping existing nodes
   *  Searches a grid across the visible area; falls back to below last node. */
  const findSpawnPosition = useCallback(
    (currentNodes: Node[]): { x: number; y: number } => {
      const vp = getViewport();
      const canvasEl = document.querySelector('.react-flow__renderer') as HTMLElement | null;
      const w = canvasEl?.clientWidth ?? 900;
      const h = canvasEl?.clientHeight ?? 600;

      // Visible flow-space bounds
      const left   = (-vp.x) / vp.zoom;
      const top    = (-vp.y) / vp.zoom;
      const right  = left + w / vp.zoom;
      const bottom = top  + h / vp.zoom;

      const STEP_X = 290;
      const STEP_Y = 150;
      const PAD    = 30;

      // Search the visible grid for a free cell (top-to-bottom, left-to-right)
      for (let cy = top + PAD; cy < bottom - PAD; cy += STEP_Y) {
        for (let cx = left + PAD; cx < right - PAD; cx += STEP_X) {
          if (isFreeSpace(cx, cy, currentNodes)) {
            return { x: cx, y: cy };
          }
        }
      }

      // Fallback: place below+right of the bottom-most existing node
      if (currentNodes.length > 0) {
        const maxY = Math.max(...currentNodes.map((n) => n.position.y));
        const last = currentNodes.find((n) => n.position.y === maxY) ?? currentNodes[currentNodes.length - 1];
        return { x: last.position.x, y: last.position.y + 180 };
      }

      // Empty canvas: centre of viewport
      const centreFlow = screenToFlowPosition({ x: w / 2, y: h / 2 });
      return { x: centreFlow.x - 130, y: centreFlow.y - 60 };
    },
    [getViewport, screenToFlowPosition, isFreeSpace]
  );

  const addChildNode = useCallback(function addChild(parentId: string) {
    setNodes((nds) => {
      const parent = nds.find((n) => n.id === parentId);
      // Default: 180px below parent, same X
      const baseX = parent ? parent.position.x : 250;
      const baseY = parent ? parent.position.y + 180 : 300;

      // Shift right until there's free space
      let cx = baseX;
      const cy = baseY;
      const STEP = 290;
      for (let attempt = 0; attempt < 8; attempt++) {
        if (isFreeSpace(cx, cy, nds)) break;
        cx += STEP;
      }

      const childId = `task-${Date.now()}`;
      const newNode: Node = {
        id: childId,
        type: 'task',
        position: { x: cx, y: cy },
        data: { ...newTaskData(), onDelete: deleteTask, onAddChild: addChild },
      };

      // Create the edge
      setEdges((eds) =>
        addEdge(
          {
            id: `e-${parentId}-${childId}`,
            source: parentId,
            target: childId,
            type: 'smoothstep',
            animated: true,
            markerEnd: { type: MarkerType.ArrowClosed, color: 'var(--color-primary)' },
            style: { stroke: 'var(--color-primary)', strokeWidth: 2 },
          },
          eds
        )
      );

      return nds.concat(newNode);
    });
  }, [deleteTask, isFreeSpace, setEdges, setNodes]);

  const addNode = () => {
    setNodes((nds) => {
      const pos = findSpawnPosition(nds);
      const newNode: Node = {
        id: `task-${Date.now()}`,
        type: 'task',
        position: pos,
        data: { ...newTaskData(), onDelete: deleteTask, onAddChild: addChildNode },
      };
      return nds.concat(newNode);
    });
  };

  const loadWorkflow = useCallback(async (wfId: string) => {
    workflowRequest.current?.abort();
    const request = new AbortController();
    workflowRequest.current = request;
    setLoadError(null);
    try {
      const { data: wf } = await api.get<Workflow>(`/workflows/${encodeURIComponent(wfId)}`, { signal: request.signal });
      if (request.signal.aborted) return;
      const settings = { timeoutMs: (wf.timeout ?? 0) / 1_000_000, failurePolicy: wf.failurePolicy };
      setWorkflowSettings(settings);
      setWorkflowName(wf.name);
      setWorkflowDesc(wf.description);

      const taskMap = wf.tasks || {};
      const taskArray = Object.values(taskMap);

      // Simple auto-layout: horizontal flow
      const newNodes: Node[] = taskArray.map((task, index) => ({
        id: task.id as string,
        type: 'task',
        position: { x: (index % 4) * 300 + 50, y: Math.floor(index / 4) * 200 + 50 },
        data: {
          label: task.name,
          description: task.description,
          status: task.status || 'PENDING',
          config: task.input ?? {},
          agentId: task.agentId && !task.agentId.startsWith('generated-') ? task.agentId : '',
          provider: task.provider || '',
          model: task.model || '',
          systemPrompt: ((task.input as Record<string, unknown>)?.system_prompt as string) || '',
          maxRetries: Number(
            (task.retryPolicy as Record<string, unknown> | undefined)?.maxRetries ??
            (task.retryPolicy as Record<string, unknown> | undefined)?.MaxRetries ??
            0
          ),
          timeoutMs: (task.timeout ?? 0) / 1_000_000,
          failurePolicy: task.failurePolicy,
          outputSchema: task.outputSchema,
          options: task.options,
          requiresApproval: Boolean(task.requiresApproval),
          onDelete: deleteTask,
          onAddChild: addChildNode,
        },
      }));

      const newEdges: Edge[] = [];
      taskArray.forEach((task) => {
        const deps = (task.dependencies as string[]) || [];
        deps.forEach((depId) => {
          newEdges.push({
            id: `e-${depId}-${task.id}`,
            source: depId,
            target: task.id as string,
            type: 'smoothstep',
            animated: true,
            markerEnd: { type: MarkerType.ArrowClosed, color: 'var(--color-primary)' },
            style: { stroke: 'var(--color-primary)', strokeWidth: 2 },
          });
        });
      });

      savedDefinition.current = JSON.stringify(workflowPayload(wf.id, wf.name, wf.description, settings, newNodes, newEdges));
      setNodes(newNodes);
      setEdges(newEdges);
      void loadExecutionPlan(wfId);
    } catch (error: unknown) {
      if (request.signal.aborted) return;
      const msg =
        error instanceof Error ? error.message : 'Failed to load workflow';
      setLoadError(msg);
      console.error('Failed to load workflow:', error);
    }
  }, [addChildNode, deleteTask, loadExecutionPlan, setEdges, setNodes]);

  useEffect(() => {
    fetchProviders();
    fetchAgents();
    if (savedWorkflowId) void loadWorkflow(savedWorkflowId);
    return () => {
      workflowRequest.current?.abort();
      planRequest.current?.abort();
      resultRequest.current?.abort();
    };
  }, [savedWorkflowId, fetchProviders, fetchAgents, loadWorkflow]);

  const onNodeClick = async (_: React.MouseEvent, node: Node) => {
    resultRequest.current?.abort();
    const request = new AbortController();
    resultRequest.current = request;
    setSelectedNode(node);
    setActiveTab('config');
    setSelectedTaskResult(null);

    if (!savedWorkflowId) return;
    try {
      const { data } = await api.get<Artifact[]>('/artifacts', {
        params: { workflowId: savedWorkflowId, taskId: node.id },
        signal: request.signal,
      });
      if (!request.signal.aborted) setSelectedTaskResult(data[0]?.data ?? null);
    } catch (error) {
      if (!request.signal.aborted) console.error('Failed to fetch task result', error);
    }
  };

  const updateNodeData = (nodeId: string, newData: Record<string, unknown>) => {
    setNodes((nds) =>
      nds.map((node) => {
        if (node.id === nodeId) {
          return { ...node, data: { ...node.data, ...newData } };
        }
        return node;
      })
    );
    setSelectedNode((prev) => {
      if (!prev || prev.id !== nodeId) return prev;
      return { ...prev, data: { ...prev.data, ...newData } };
    });
  };

  const buildPayload = () => workflowPayload(
    savedWorkflowId ?? undefined, workflowName, workflowDesc, workflowSettings, nodes, edges
  );

  const saveWorkflow = async () => {
    if (workflowName.trim() === '') {
      setSaveError('Workflow name is required.');
      return;
    }
    setIsSaving(true);
    setSaveError(null);
    try {
      const payload = buildPayload();
      if (!savedWorkflowId) {
        const { data } = await api.post<Workflow>('/workflows', payload);
        navigate(`/workflows/${encodeURIComponent(data.id)}`, { replace: true });
      } else {
        await api.put(`/workflows/${encodeURIComponent(savedWorkflowId)}`, payload);
        savedDefinition.current = JSON.stringify(payload);
        await loadExecutionPlan(savedWorkflowId);
      }
    } catch (error: unknown) {
      let msg = 'Failed to save workflow.';
      if (error instanceof Error) msg = error.message;
      const axiosErr = error as Record<string, unknown>;
      if (axiosErr.response && typeof axiosErr.response === 'object') {
        const resp = axiosErr.response as Record<string, unknown>;
        if (resp.data && typeof resp.data === 'object') {
          const data = resp.data as Record<string, string>;
          if (data.error) msg = data.error;
        }
      }
      setSaveError(msg);
    } finally {
      setIsSaving(false);
    }
  };

  const handleValidate = async () => {
    if (workflowName.trim() === '') {
      setValidationBanner({ ok: false, msg: 'Workflow name is required.' });
      return;
    }
    setIsValidating(true);
    setValidationBanner(null);
    setPlanError(null);
    try {
      const payload = buildPayload();
      const { data } = await api.post<ExecutionPlan & { valid: boolean }>('/workflows/validate', payload);
      setExecutionPlan(data);
      setValidationBanner({ ok: true, msg: `Graph valid · ${data.stages.length} stage${data.stages.length === 1 ? '' : 's'}, ${data.nodes.length} task${data.nodes.length === 1 ? '' : 's'}` });
    } catch (error: unknown) {
      const msg = error instanceof Error ? error.message : 'Workflow graph validation failed.';
      setValidationBanner({ ok: false, msg });
      setPlanError(msg);
    } finally {
      setIsValidating(false);
    }
  };

  const handleExecute = async () => {
    if (!savedWorkflowId || id === 'new') {
      setSaveError('Save the workflow first before executing.');
      return;
    }
    try {
      if (savedDefinition.current !== JSON.stringify(buildPayload())) {
        setSaveError('Save your changes before executing.');
        return;
      }
    } catch (error) {
      setSaveError(error instanceof Error ? error.message : 'Invalid execution options.');
      return;
    }
    setIsExecuting(true);
    setSaveError(null);
    setLastRunId(null);
    setExecLogs([]);
    setShowExecPanel(true);

    try {
      const { data } = await api.post<{ runId?: string }>(`/workflows/${encodeURIComponent(savedWorkflowId)}/execute`, {});
      if (data?.runId) setLastRunId(data.runId);
      toast.success('Workflow execution started.');
    } catch (error: unknown) {
      const msg = error instanceof Error ? error.message : 'The server could not start this workflow.';
      setSaveError(msg);
      toast.error(`Execution failed: ${msg}`);
    }
    await loadExecutionPlan(savedWorkflowId);
    setIsExecuting(false);
  };

  return (
    <div style={{ height: 'calc(100vh - 3rem)' }} className="w-full flex flex-col">
      {/* Top Toolbar */}
      <div className="h-12 border-b border-border bg-card px-4 flex items-center justify-between z-10 shrink-0 shadow-sm">
        <div className="flex items-center gap-2">
          <button
            onClick={() => navigate('/workflows')}
            className="p-1.5 hover:bg-secondary rounded text-muted-foreground transition-colors mr-2"
          >
            <ArrowLeft size={16} />
          </button>
          <div className="flex items-center gap-3">
            <input
              value={workflowName}
              onChange={(e) => setWorkflowName(e.target.value)}
              className="bg-transparent font-semibold text-sm focus:outline-none focus:ring-1 focus:ring-primary rounded px-1.5 py-0.5 w-[200px]"
              placeholder="Workflow Name"
            />
            <span className="text-xs text-muted-foreground bg-secondary px-1.5 py-0.5 rounded font-mono">
              {savedWorkflowId && id !== 'new' ? savedWorkflowId : 'Draft'}
            </span>
          </div>
        </div>

        <div className="flex items-center gap-2">
          {saveError && (
            <div role="alert" className="flex items-center gap-1.5 text-xs text-red-600 bg-red-50 border border-red-200 rounded px-2 py-1 max-w-[260px]">
              <AlertCircle size={12} className="shrink-0" />
              <span className="truncate">{saveError}</span>
            </div>
          )}
          {validationBanner && (
            <div
              role="status"
              className={cn(
                'flex items-center gap-1.5 text-xs rounded px-2 py-1 border max-w-[280px]',
                validationBanner.ok
                  ? 'text-emerald-700 bg-emerald-50 border-emerald-200'
                  : 'text-red-600 bg-red-50 border-red-200'
              )}
            >
              {validationBanner.ok ? <CheckCircle2 size={12} className="shrink-0" /> : <AlertCircle size={12} className="shrink-0" />}
              <span className="truncate">{validationBanner.msg}</span>
            </div>
          )}
          {lastRunId && (
            <Link
              to={`/executions?run=${encodeURIComponent(lastRunId)}`}
              className="text-xs font-medium text-primary hover:underline px-2 py-1"
            >
              Open Run &amp; Approvals →
            </Link>
          )}
          <button
            type="button"
            onClick={() => void handleValidate()}
            disabled={isValidating || isExecuting}
            className="flex items-center gap-1.5 px-3 py-1.5 rounded-md border border-border text-xs font-medium hover:bg-secondary transition-colors disabled:opacity-50"
          >
            {isValidating ? <Loader2 size={14} className="animate-spin" /> : <ShieldCheck size={14} />}
            Validate
          </button>
          {savedWorkflowId && id !== 'new' && (
            <button
              type="button"
              onClick={() => {
                setPkgId(`${savedWorkflowId}-tpl`);
                setPkgName(workflowName);
                setPkgDesc(workflowDesc);
                setPkgError('');
                setShowPackageModal(true);
              }}
              className="flex items-center gap-1.5 px-3 py-1.5 rounded-md border border-border text-xs font-medium hover:bg-secondary transition-colors"
            >
              <Package size={14} />
              Package as Template
            </button>
          )}
          <button
            onClick={saveWorkflow}
            disabled={isSaving || isExecuting}
            className="flex items-center gap-1.5 px-3 py-1.5 rounded-md border border-border text-xs font-medium hover:bg-secondary transition-colors disabled:opacity-50"
          >
            {isSaving ? <Loader2 size={14} className="animate-spin" /> : <Save size={14} />}
            {isSaving ? 'Saving...' : 'Save Workflow'}
          </button>
          <div className="w-px h-4 bg-border mx-1" />
          
          <button
            onClick={handleExecute}
            disabled={isExecuting || !savedWorkflowId || id === 'new'}
            className="flex items-center gap-1.5 px-3 py-1.5 rounded-md bg-primary text-primary-foreground text-xs font-medium hover:opacity-90 transition-opacity disabled:opacity-50"
            title={(!savedWorkflowId || id === 'new') ? 'Save the workflow first' : 'Execute workflow'}
          >
            {isExecuting ? <Loader2 size={14} className="animate-spin" /> : <Play size={14} />}
            {isExecuting ? 'Executing...' : 'Execute'}
          </button>
        </div>
      </div>

      {loadError && (
        <div className="bg-red-500/10 border-b border-red-500/20 px-4 py-2 flex items-center gap-2 text-red-600 text-xs">
          <AlertCircle size={14} />
          <span>{loadError}</span>
          <button onClick={() => id && loadWorkflow(id)} className="ml-auto font-medium hover:underline">
            Retry
          </button>
        </div>
      )}

      {showPackageModal && savedWorkflowId && (
        <div className="fixed inset-0 bg-black/50 z-50 flex items-center justify-center p-4" onClick={() => setShowPackageModal(false)}>
          <form
            className="bg-card border border-border rounded-lg shadow-xl w-full max-w-md p-5 space-y-4 text-sm"
            onClick={(e) => e.stopPropagation()}
            onSubmit={async (e) => {
              e.preventDefault();
              setPkgBusy(true);
              setPkgError('');
              try {
                const { data } = await api.post<{ id: string; version: number }>('/templates/package', {
                  id: pkgId.trim(),
                  name: pkgName.trim(),
                  description: pkgDesc.trim(),
                  workflowId: savedWorkflowId,
                  publish: pkgPublish,
                });
                toast.success(`Packaged template ${data.id} v${data.version}${pkgPublish ? ' (published)' : ''}.`);
                setShowPackageModal(false);
              } catch (err) {
                setPkgError(err instanceof Error ? err.message : 'Packaging failed');
              } finally {
                setPkgBusy(false);
              }
            }}
          >
            <h3 className="font-semibold text-base flex items-center gap-2">
              <Package size={16} className="text-primary" /> Package as Template
            </h3>
            <p className="text-xs text-muted-foreground">
              Creates a reusable, credential-free template version with this workflow and its referenced agents and skills.
            </p>
            {pkgError && <p role="alert" className="text-xs text-red-600">{pkgError}</p>}
            <label className="block space-y-1 text-xs">
              <span className="font-semibold">Template ID</span>
              <input required value={pkgId} onChange={(e) => setPkgId(e.target.value)} className="w-full rounded border border-border bg-background px-2.5 py-1.5" />
            </label>
            <label className="block space-y-1 text-xs">
              <span className="font-semibold">Name</span>
              <input required value={pkgName} onChange={(e) => setPkgName(e.target.value)} className="w-full rounded border border-border bg-background px-2.5 py-1.5" />
            </label>
            <label className="block space-y-1 text-xs">
              <span className="font-semibold">Description</span>
              <textarea rows={2} value={pkgDesc} onChange={(e) => setPkgDesc(e.target.value)} className="w-full rounded border border-border bg-background px-2.5 py-1.5" />
            </label>
            <label className="inline-flex items-center gap-2 text-xs">
              <input type="checkbox" checked={pkgPublish} onChange={(e) => setPkgPublish(e.target.checked)} className="accent-primary" />
              Publish immediately
            </label>
            <div className="flex justify-end gap-2 pt-2 border-t border-border">
              <button type="button" onClick={() => setShowPackageModal(false)} className="rounded border border-border px-3 py-1.5 text-xs">Cancel</button>
              <button type="submit" disabled={pkgBusy} className="rounded bg-primary px-3 py-1.5 text-xs font-medium text-primary-foreground">
                {pkgBusy ? 'Packaging…' : 'Create template'}
              </button>
            </div>
          </form>
        </div>
      )}

      <div className="flex-1 flex overflow-hidden">
        {/* Canvas Area */}
        <div className="flex-1 relative bg-background">
          <ReactFlow
            nodes={nodes}
            edges={edges}
            onNodesChange={onNodesChange}
            onEdgesChange={onEdgesChange}
            onConnect={onConnect}
            isValidConnection={(connection) => canConnect(connection.source, connection.target, edges)}
            onNodeClick={onNodeClick}
            onPaneClick={() => setSelectedNode(null)}
            nodeTypes={nodeTypes as never}
            fitView
            fitViewOptions={{ padding: 0.2 }}
            minZoom={0.2}
            maxZoom={1.5}
            connectionMode={ConnectionMode.Loose}
            connectionLineStyle={{ stroke: 'var(--color-primary)', strokeWidth: 2 }}
            className="[&_.react-flow__controls-button]:bg-card [&_.react-flow__controls-button]:border-border [&_.react-flow__controls-button]:fill-foreground"
          >
            <Background color="var(--color-border)" gap={24} variant={BackgroundVariant.Dots} />
            <Controls className="!mb-6 !ml-6" />
            <Panel position="top-left" className="!mt-4 !ml-4">
              <button
                onClick={addNode}
                className="flex items-center gap-1.5 bg-card border border-border shadow-sm px-3 py-1.5 rounded-md text-sm font-medium hover:bg-secondary transition-colors"
              >
                <Plus size={16} />
                Add Task Node
              </button>
            </Panel>
            <Panel position="top-right" className="!mt-4 !mr-4">
              <div className="w-[320px] max-h-[420px] overflow-y-auto rounded-md border border-border bg-card shadow-sm">
                <div className="flex items-center justify-between border-b border-border px-3 py-2">
                  <div className="flex items-center gap-2 text-xs font-semibold text-foreground">
                    <GitBranch size={14} className="text-muted-foreground" />
                    Execution Plan
                  </div>
                  {executionPlan && (
                    <span className="text-[10px] text-muted-foreground">
                      {executionPlan.nodes.length} tasks / {executionPlan.edges.length} deps
                    </span>
                  )}
                </div>
                <div className="p-3">
                  {planError ? (
                    <div className="rounded border border-red-500/20 bg-red-500/10 p-2 text-xs text-red-600">
                      {planError}
                    </div>
                  ) : !savedWorkflowId || id === 'new' ? (
                    <div className="text-xs text-muted-foreground">Save the workflow to compile its plan.</div>
                  ) : !executionPlan ? (
                    <div className="flex items-center gap-2 text-xs text-muted-foreground">
                      <Loader2 size={12} className="animate-spin" />
                      Loading plan...
                    </div>
                  ) : executionPlan.stages.length === 0 ? (
                    <div className="text-xs text-muted-foreground">No executable stages. Add at least one task.</div>
                  ) : (
                    <div className="space-y-3">
                      {executionPlan.stages.map((stage) => (
                        <div key={stage.level} className="space-y-1.5">
                          <div className="text-[10px] font-semibold uppercase tracking-wide text-muted-foreground">
                            Stage {stage.level + 1}
                          </div>
                          <div className="space-y-1">
                            {stage.taskIds.map((taskId) => {
                              const task = executionPlan.nodes.find((n) => n.id === taskId);
                              const status = (task?.status || 'PENDING').toUpperCase();
                              const statusClass =
                                status === 'COMPLETED' ? 'bg-green-500/10 text-green-700 border-green-500/20'
                                : status === 'RUNNING' ? 'bg-blue-500/10 text-blue-700 border-blue-500/20'
                                : status === 'FAILED' ? 'bg-red-500/10 text-red-700 border-red-500/20'
                                : status === 'WAITING_FOR_APPROVAL' ? 'bg-amber-500/10 text-amber-700 border-amber-500/20'
                                : 'bg-secondary text-muted-foreground border-border';
                              return (
                                <div key={taskId} className="flex items-center justify-between gap-2 rounded border border-border bg-background px-2 py-1.5">
                                  <div className="min-w-0">
                                    <div className="truncate text-xs font-medium text-foreground">{task?.name || taskId}</div>
                                    <div className="truncate text-[10px] text-muted-foreground">
                                      {taskId}
                                      {task?.maxRetries ? ` · retries ${task.attempt}/${task.maxRetries}` : ''}
                                      {task?.requiresApproval ? ' · approval' : ''}
                                    </div>
                                  </div>
                                  <span className={cn('shrink-0 rounded border px-1.5 py-0.5 text-[10px] font-semibold', statusClass)}>
                                    {status}
                                  </span>
                                </div>
                              );
                            })}
                          </div>
                        </div>
                      ))}
                    </div>
                  )}
                </div>
              </div>
            </Panel>
          </ReactFlow>
        </div>

        {/* Execution Log Panel */}
        {showExecPanel && (
          <div className="border-l border-border bg-card flex flex-col shrink-0 z-10"
               style={{ width: '340px' }}>
            <div className="h-12 border-b border-border flex items-center justify-between px-4 shrink-0 bg-muted/30">
              <h3 className="font-semibold text-sm flex items-center gap-2">
                <Terminal size={14} className="text-muted-foreground" />
                Execution Log
              </h3>
              <button onClick={() => setShowExecPanel(false)}
                className="text-muted-foreground hover:text-foreground p-1 rounded hover:bg-secondary text-xs">
                ✕
              </button>
            </div>
            <div className="flex-1 overflow-y-auto p-3 space-y-2 font-mono text-[11px]">
              {execLogs.length === 0 ? (
                <div className="text-muted-foreground text-center py-8 text-xs font-sans">
                  <Loader2 size={16} className="animate-spin mx-auto mb-2" />
                  Waiting for events...
                </div>
              ) : (
                execLogs.map((log, i) => {
                  const isError = log.type.includes('FAILED');
                  const isOk = log.type.includes('COMPLETED');
                  const isRunning = log.type.includes('STARTED');
                  return (
                    <div key={i} className={cn(
                      'flex gap-2 items-start p-2 rounded text-[11px] border',
                      isError  ? 'bg-red-500/5 border-red-500/20 text-red-700'
                      : isOk   ? 'bg-green-500/5 border-green-500/20 text-green-700'
                      : isRunning ? 'bg-blue-500/5 border-blue-500/20 text-blue-700'
                      : 'bg-muted/30 border-border text-muted-foreground'
                    )}>
                      <span className="shrink-0 opacity-60">{log.time}</span>
                      <span className="break-all">{log.msg}</span>
                    </div>
                  );
                })
              )}
              <div ref={logsEndRef} />
            </div>
          </div>
        )}

        {/* Task Properties Inspector */}
        {selectedNode && (
          <div className="w-[380px] border-l border-border bg-card flex flex-col shadow-xl z-20 shrink-0">
            <div className="h-12 border-b border-border flex items-center justify-between px-4 shrink-0 bg-muted/30">
              <h3 className="font-semibold text-sm flex items-center gap-2">
                <Settings2 size={16} className="text-muted-foreground" />
                Task Configuration
              </h3>
              <button
                onClick={() => setSelectedNode(null)}
                className="text-muted-foreground hover:text-foreground p-1 rounded hover:bg-secondary"
              >
                &times;
              </button>
            </div>

            <div className="flex border-b border-border px-2 pt-2 gap-1 bg-muted/10 shrink-0">
              {(['config', 'prompt', 'result', 'advanced'] as const).map((tab) => (
                <button
                  key={tab}
                  onClick={() => setActiveTab(tab)}
                  className={cn(
                    'px-3 py-1.5 text-xs font-medium border-b-2 transition-colors capitalize',
                    activeTab === tab
                      ? 'border-primary text-foreground'
                      : 'border-transparent text-muted-foreground hover:text-foreground'
                  )}
                >
                  {tab === 'config' ? 'General' : tab === 'prompt' ? 'Prompt' : tab === 'result' ? 'Result' : 'Advanced'}
                </button>
              ))}
            </div>

            <div className="flex-1 overflow-y-auto p-4 space-y-5 text-sm">
              {activeTab === 'config' && (
                <>
                  <div className="space-y-1.5">
                    <label className="text-xs font-semibold text-foreground">Task Name</label>
                    <input
                      value={(selectedNode.data.label as string) || ''}
                      onChange={(e) => updateNodeData(selectedNode.id, { label: e.target.value })}
                      className="w-full bg-background border border-border rounded-md px-2.5 py-1.5 text-sm focus:outline-none focus:ring-1 focus:ring-primary"
                    />
                  </div>

                  <div className="space-y-1.5">
                    <label className="text-xs font-semibold text-foreground">Description</label>
                    <textarea
                      value={(selectedNode.data.description as string) || ''}
                      onChange={(e) => updateNodeData(selectedNode.id, { description: e.target.value })}
                      className="w-full bg-background border border-border rounded-md px-2.5 py-1.5 text-sm focus:outline-none focus:ring-1 focus:ring-primary h-20 resize-none"
                    />
                  </div>

                  <div className="space-y-1.5 pt-2 border-t border-border">
                    <label className="text-xs font-semibold text-foreground" htmlFor="task-agent-select">Agent (optional)</label>
                    <select
                      id="task-agent-select"
                      value={(selectedNode.data.agentId as string) || ''}
                      onChange={(e) => {
                        const chosenId = e.target.value;
                        const found = agents.data.find((a) => a.id === chosenId);
                        if (found) {
                          updateNodeData(selectedNode.id, {
                            agentId: found.id,
                            provider: found.provider || (selectedNode.data.provider as string) || '',
                            model: found.model || (selectedNode.data.model as string) || '',
                            systemPrompt: found.systemPrompt || (selectedNode.data.systemPrompt as string) || '',
                          });
                        } else {
                          updateNodeData(selectedNode.id, { agentId: '' });
                        }
                      }}
                      className="w-full bg-background border border-border rounded-md px-2.5 py-1.5 text-sm focus:outline-none focus:ring-1 focus:ring-primary"
                    >
                      <option value="">None (use custom provider/model)</option>
                      {agents.data
                        .filter((a) => !a.id.startsWith('generated-'))
                        .map((a) => (
                          <option key={a.id} value={a.id}>
                            {a.name || a.id}{a.provider ? ` · ${a.provider}/${a.model}` : ''}
                          </option>
                        ))}
                    </select>
                  </div>

                  <div className="space-y-1.5">
                    <label className="text-xs font-semibold text-foreground" htmlFor="task-provider-select">Provider</label>
                    <select
                      id="task-provider-select"
                      value={(selectedNode.data.provider as string) || ''}
                      onChange={(e) => updateNodeData(selectedNode.id, { provider: e.target.value, model: '' })}
                      className="w-full bg-background border border-border rounded-md px-2.5 py-1.5 text-sm focus:outline-none focus:ring-1 focus:ring-primary"
                    >
                      <option value="">Select Provider</option>
                      {providers.data.map((p) => (
                        <option key={p.name} value={p.name}>{p.name}</option>
                      ))}
                    </select>
                  </div>

                  {!!selectedNode.data.provider && (
                    <div className="space-y-1.5">
                      <label className="text-xs font-semibold text-foreground" htmlFor="task-model-select">Model</label>
                      <select
                        id="task-model-select"
                        value={(selectedNode.data.model as string) || ''}
                        onChange={(e) => updateNodeData(selectedNode.id, { model: e.target.value })}
                        className="w-full bg-background border border-border rounded-md px-2.5 py-1.5 text-sm focus:outline-none focus:ring-1 focus:ring-primary"
                      >
                        <option value="">Default for Provider</option>
                        {providers.data
                          .find((p) => p.name === selectedNode.data.provider)
                          ?.models.map((m) => (
                            <option key={m} value={m}>{m}</option>
                          ))}
                      </select>
                    </div>
                  )}
                </>
              )}

              {activeTab === 'prompt' && (
                <div className="space-y-4">
                  <div className="space-y-1.5">
                    <label className="text-xs font-semibold text-foreground" htmlFor="task-prompt-input">Task Prompt</label>
                    <p className="text-[10px] text-muted-foreground">
                      What should this task produce? No JSON needed.
                    </p>
                    <textarea
                      id="task-prompt-input"
                      value={String(((selectedNode.data.config as Record<string, unknown> | undefined)?.prompt) ?? '')}
                      onChange={(e) =>
                        updateNodeData(selectedNode.id, {
                          config: { ...((selectedNode.data.config as Record<string, unknown>) ?? {}), prompt: e.target.value },
                        })
                      }
                      className="w-full bg-background text-xs border border-border rounded-md px-2.5 py-2 focus:outline-none focus:ring-1 focus:ring-primary h-32 resize-y"
                      placeholder="Summarize the latest sales metrics and highlight risks…"
                    />
                  </div>
                  <div className="space-y-1.5">
                    <label className="text-xs font-semibold text-foreground" htmlFor="task-system-prompt">System Prompt</label>
                    <p className="text-[10px] text-muted-foreground">
                      Optional instructions sent as the system message before task execution.
                    </p>
                    <textarea
                      id="task-system-prompt"
                      value={(selectedNode.data.systemPrompt as string) || ''}
                      onChange={(e) => updateNodeData(selectedNode.id, { systemPrompt: e.target.value })}
                      className="w-full bg-secondary/30 font-mono text-xs border border-border rounded-md px-2.5 py-2 focus:outline-none focus:ring-1 focus:ring-primary h-36 resize-y"
                      placeholder="You are an expert orchestration agent tasked with..."
                    />
                  </div>
                </div>
              )}

              {activeTab === 'result' && (
                <div className="space-y-4">
                  <div className="space-y-1.5">
                    <label className="text-xs font-semibold text-foreground">Task Output</label>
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
                    <label className="text-xs font-semibold text-foreground">Retry Policy</label>
                    <div className="grid grid-cols-2 gap-2">
                      <div>
                        <label className="text-[10px] text-muted-foreground block mb-1">Max Retries</label>
                        <input
                          type="number"
                          min={0}
                          max={10}
                          value={(selectedNode.data.maxRetries as number) ?? 3}
                          onChange={(e) => updateNodeData(selectedNode.id, { maxRetries: parseInt(e.target.value, 10) || 0 })}
                          className="w-full bg-background border border-border rounded-md px-2.5 py-1 text-xs"
                        />
                      </div>
                      <div>
                        <label className="text-[10px] text-muted-foreground block mb-1">Timeout (ms)</label>
                        <input
                          type="number"
                          min={1000}
                          step={1000}
                          value={(selectedNode.data.timeoutMs as number) ?? 0}
                          onChange={(e) => updateNodeData(selectedNode.id, { timeoutMs: Number(e.target.value) })}
                          className="w-full bg-background border border-border rounded-md px-2.5 py-1 text-xs"
                        />
                      </div>
                    </div>
                  </div>

                  <label className="flex items-center justify-between gap-3 rounded-md border border-border bg-background px-3 py-2">
                    <span>
                      <span className="block text-xs font-semibold text-foreground">Require Approval</span>
                      <span className="block text-[10px] text-muted-foreground">Pause before executing this task.</span>
                    </span>
                    <input
                      type="checkbox"
                      checked={Boolean(selectedNode.data.requiresApproval)}
                      onChange={(e) => updateNodeData(selectedNode.id, { requiresApproval: e.target.checked })}
                      className="h-4 w-4 accent-primary"
                    />
                  </label>

                  <div className="grid grid-cols-2 gap-2">
                    <label className="space-y-1">
                      <span className="text-xs font-semibold block">Failure Policy</span>
                      <select
                        value={(selectedNode.data.failurePolicy as string) || ''}
                        onChange={(e) => updateNodeData(selectedNode.id, { failurePolicy: e.target.value || undefined })}
                        className="w-full bg-background border border-border rounded-md px-2 py-1.5 text-xs"
                      >
                        <option value="">Workflow default</option>
                        <option value="FAIL_FAST">Fail fast</option>
                        <option value="CONTINUE_ON_FAILURE">Continue on failure</option>
                      </select>
                    </label>
                    <label className="space-y-1">
                      <span className="text-xs font-semibold block">Join Mode</span>
                      <select
                        value={String(((selectedNode.data.options as Record<string, unknown> | undefined)?.join) ?? 'all')}
                        onChange={(e) => {
                          const current = { ...((selectedNode.data.options as Record<string, unknown>) ?? {}) };
                          if (e.target.value === 'all') delete current.join;
                          else current.join = e.target.value;
                          const next = Object.keys(current).length > 0 ? current : undefined;
                          updateNodeData(selectedNode.id, { options: next, optionsText: undefined });
                        }}
                        className="w-full bg-background border border-border rounded-md px-2 py-1.5 text-xs"
                      >
                        <option value="all">Wait for all</option>
                        <option value="any">Run on first</option>
                      </select>
                    </label>
                  </div>

                  <details className="rounded border border-border bg-muted/20 p-2">
                    <summary className="cursor-pointer text-xs font-medium text-muted-foreground">
                      Raw execution options (optional)
                    </summary>
                    <label className="block space-y-1.5 mt-2">
                      <textarea
                        className="w-full rounded border border-border bg-background px-2.5 py-2 font-mono text-xs"
                        rows={5}
                        spellCheck={false}
                        placeholder='{"join":"any"}'
                        value={(selectedNode.data.optionsText as string | undefined) ??
                          (selectedNode.data.options ? JSON.stringify(selectedNode.data.options, null, 2) : '')}
                        onChange={(event) => updateNodeData(selectedNode.id, { optionsText: event.target.value })}
                      />
                      <span className="block text-[10px] text-muted-foreground">Optional overrides for branch conditions, iteration, context limits, or inline images.</span>
                    </label>
                  </details>

                  <div className="pt-8">
                    <button
                      onClick={() => {
                        setNodes((nds) => nds.filter((n) => n.id !== selectedNode.id));
                        setEdges((eds) => eds.filter((e) => e.source !== selectedNode.id && e.target !== selectedNode.id));
                        setSelectedNode(null);
                      }}
                      className="w-full flex items-center justify-center gap-1.5 text-red-600 border border-red-200 bg-red-50 hover:bg-red-100 py-1.5 rounded-md text-xs font-medium transition-colors"
                    >
                      Remove Task Node
                    </button>
                  </div>
                </div>
              )}
            </div>
          </div>
        )}
      </div>
    </div>
  );
}
