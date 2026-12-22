import { useState, useCallback, useEffect, useMemo, useRef } from 'react';
import { useParams, useNavigate, Link } from 'react-router-dom';
import {
  ReactFlow,
  Background,
  Controls,
  MiniMap,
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
  type OnConnectStart,
  type OnConnectEnd,
} from '@xyflow/react';
import '@xyflow/react/dist/style.css';

import TaskNode from '@/components/builder/TaskNode';
import { TaskInspector, type InspectorTab } from '@/components/builder/TaskInspector';
import {
  Save, Play, Plus, ArrowLeft, Loader2, AlertCircle, Terminal, GitBranch,
  CheckCircle2, ShieldCheck, Package, Undo2, Redo2, LayoutGrid, Map as MapIcon,
  ChevronRight, ChevronDown, Copy, Trash2, Unlink, Eye,
} from 'lucide-react';
import { useWorkflowStore } from '@/store/useWorkflowStore';
import { toast } from '@/store/useToastStore';
import { useDirtyGuard } from '@/context/DirtyGuardContext';
import { useSession } from '@/context/SessionContext';
import { getCapabilities } from '@/lib/permissions';
import {
  canConnect,
  cloneHistoryEntry,
  computeAutoLayout,
  isBoundAgentId,
  newTaskData,
  normalizeGraphSnapshot,
  workflowPayload,
  type WorkflowSettings,
} from '@/lib/workflowGraph';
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

function createStyledEdge(params: { id?: string; source: string; target: string }): Edge {
  return {
    id: params.id ?? `e-${params.source}-${params.target}`,
    source: params.source,
    target: params.target,
    type: 'smoothstep',
    animated: true,
    selectable: true,
    deletable: true,
    interactionWidth: 24,
    markerEnd: { type: MarkerType.ArrowClosed, color: 'var(--color-primary)' },
    style: { stroke: 'var(--color-primary)', strokeWidth: 2 },
  };
}

function pointerClientXY(event: MouseEvent | TouchEvent): { x: number; y: number } | null {
  if ('changedTouches' in event && event.changedTouches.length > 0) {
    return { x: event.changedTouches[0].clientX, y: event.changedTouches[0].clientY };
  }
  if ('clientX' in event && typeof event.clientX === 'number') {
    return { x: event.clientX, y: event.clientY };
  }
  return null;
}

function nodeIdAtPoint(x: number, y: number): string | null {
  const els = document.elementsFromPoint(x, y);
  for (const el of els) {
    if (el.closest?.('.react-flow__panel')) return null;
    const nodeEl = el.closest?.('.react-flow__node');
    const nodeId = nodeEl?.getAttribute('data-id');
    if (nodeId) return nodeId;
  }
  const PAD = 8;
  const nodeEls = document.querySelectorAll('.react-flow__node[data-id]');
  for (let i = nodeEls.length - 1; i >= 0; i -= 1) {
    const el = nodeEls[i];
    const rect = el.getBoundingClientRect();
    if (x >= rect.left - PAD && x <= rect.right + PAD && y >= rect.top - PAD && y <= rect.bottom + PAD) {
      return el.getAttribute('data-id');
    }
  }
  return null;
}

export default function WorkflowBuilderPage() {
  const { id } = useParams();
  return (
    <ReactFlowProvider>
      <WorkflowBuilderPageInner key={id ?? 'new'} />
    </ReactFlowProvider>
  );
}

function WorkflowBuilderPageInner() {
  const { id } = useParams();
  const navigate = useNavigate();
  const { role } = useSession();
  const caps = getCapabilities(role);
  const canEdit = !role || caps.canAuthor;
  const canExecute = !role || caps.canOperate;
  const canValidate = !role || caps.canValidate;

  const { registerGuard, confirmLeave } = useDirtyGuard();
  const { providers, fetchProviders, agents, fetchAgents } = useWorkflowStore();
  const { addListener } = useWsContext();

  const [nodes, setNodes, onNodesChange] = useNodesState<Node>([]);
  const [edges, setEdges, onEdgesChange] = useEdgesState<Edge>([]);
  const [selectedNode, setSelectedNode] = useState<Node | null>(null);
  const [isSaving, setIsSaving] = useState(false);
  const [isExecuting, setIsExecuting] = useState(false);
  const [isValidating, setIsValidating] = useState(false);
  const [validationBanner, setValidationBanner] = useState<{ ok: boolean; msg: string } | null>(null);
  const [lastSavedAt, setLastSavedAt] = useState<string | null>(null);
  const [lastRunId, setLastRunId] = useState<string | null>(null);
  const [lastRunStatus, setLastRunStatus] = useState<string | null>(null);
  const [showPackageModal, setShowPackageModal] = useState(false);
  const [pkgId, setPkgId] = useState('');
  const [pkgName, setPkgName] = useState('');
  const [pkgDesc, setPkgDesc] = useState('');
  const [pkgPublish, setPkgPublish] = useState(true);
  const [pkgBusy, setPkgBusy] = useState(false);
  const [pkgError, setPkgError] = useState('');
  const [workflowName, setWorkflowName] = useState('Untitled Workflow');
  const [workflowDesc, setWorkflowDesc] = useState('');
  const [activeTab, setActiveTab] = useState<InspectorTab>('config');
  const [saveError, setSaveError] = useState<string | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const savedWorkflowId = id ?? null;

  const [isCompact, setIsCompact] = useState(() =>
    typeof window !== 'undefined' ? window.innerWidth < 1024 : false,
  );
  const [planOpen, setPlanOpen] = useState(() =>
    typeof window !== 'undefined' ? window.innerWidth >= 1024 : true,
  );
  const [showMiniMap, setShowMiniMap] = useState(false);

  const initialEmptySnapshot = useMemo(
    () => normalizeGraphSnapshot(undefined, 'Untitled Workflow', '', { timeoutMs: 0 }, [], []),
    [],
  );
  const [savedSnapshot, setSavedSnapshot] = useState<string>(
    () => (savedWorkflowId ? '' : initialEmptySnapshot),
  );
  const savedLoadedRef = useRef(!savedWorkflowId);
  const bypassGuardRef = useRef(false);

  const [contextMenu, setContextMenu] = useState<
    | { kind: 'node'; id: string; x: number; y: number }
    | { kind: 'edge'; id: string; x: number; y: number }
    | null
  >(null);

  const undoStack = useRef<Array<{ nodes: Node[]; edges: Edge[] }>>([]);
  const redoStack = useRef<Array<{ nodes: Node[]; edges: Edge[] }>>([]);
  const pendingEditBaselineRef = useRef<{ snapshot: string; entry: { nodes: Node[]; edges: Edge[] } } | null>(null);
  const dragStartRef = useRef<{ positions: string; entry: { nodes: Node[]; edges: Edge[] } } | null>(null);
  const [historyMeta, setHistoryMeta] = useState({ canUndo: false, canRedo: false });

  const [selectedTaskResult, setSelectedTaskResult] = useState<unknown>(null);
  const [workflowSettings, setWorkflowSettings] = useState<WorkflowSettings>({ timeoutMs: 0, failurePolicy: undefined });

  const workflowRequest = useRef<AbortController | null>(null);
  const planRequest = useRef<AbortController | null>(null);
  const resultRequest = useRef<AbortController | null>(null);
  const canvasWrapRef = useRef<HTMLDivElement | null>(null);
  const [executionPlan, setExecutionPlan] = useState<ExecutionPlan | null>(null);
  const [planError, setPlanError] = useState<string | null>(null);

  // Live execution log
  interface ExecLog { type: string; taskId?: string; runId?: string; msg: string; time: string }
  const [execLogs, setExecLogs] = useState<ExecLog[]>([]);
  const [showExecPanel, setShowExecPanel] = useState(false);
  const logsEndRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    const mq = window.matchMedia('(max-width: 1023px)');
    const onChange = () => {
      setIsCompact(mq.matches);
      if (mq.matches) setPlanOpen(false);
    };
    mq.addEventListener('change', onChange);
    return () => mq.removeEventListener('change', onChange);
  }, []);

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

  const lastRunIdRef = useRef<string | null>(lastRunId);
  useEffect(() => { lastRunIdRef.current = lastRunId; }, [lastRunId]);

  // Subscribe to WS events for this workflow (scoped to lastRunId when launched from this view)
  useEffect(() => {
    const currentWfId = savedWorkflowId;
    if (!currentWfId) return;

    const unsubscribe = addListener((e: WsEvent) => {
      if (e.workflowId !== currentWfId) return;
      const activeRun = lastRunIdRef.current;
      if (activeRun && e.runId && e.runId !== activeRun) return;

      const time = new Date().toLocaleTimeString();
      let msg = '';

      switch (e.type) {
        case 'WORKFLOW_STARTED':
          resultRequest.current?.abort();
          setSelectedTaskResult(null);
          setLastRunStatus('RUNNING');
          msg = 'Workflow execution started';
          break;
        case 'WORKFLOW_COMPLETED':
          setLastRunStatus('COMPLETED');
          void loadExecutionPlan(currentWfId);
          msg = '✓ Workflow completed successfully';
          break;
        case 'WORKFLOW_FAILED':
          setLastRunStatus('FAILED');
          void loadExecutionPlan(currentWfId);
          msg = `✗ Workflow failed: ${(e.payload?.error as string) ?? 'unknown error'}`;
          break;
        case 'TASK_STARTED': msg = `Task started: ${e.taskId}`; break;
        case 'TASK_COMPLETED': msg = `✓ Task completed: ${e.taskId}`; break;
        case 'TASK_SKIPPED': msg = `Task skipped: ${e.taskId}`; break;
        case 'TASK_CANCELED': msg = `Task canceled: ${e.taskId}`; break;
        case 'TASK_FAILED': {
          const errMsg = (e.payload?.error as string) ?? 'unknown error';
          msg = `✗ Task failed: ${e.taskId} — ${errMsg}`;
          break;
        }
        case 'TASK_WAITING_FOR_APPROVAL': msg = `⏸ Task waiting for approval: ${e.taskId}`; break;
        default: msg = `${e.type} — task: ${e.taskId ?? 'n/a'}`;
      }

      setExecLogs((prev) => [...prev.slice(-199), { type: e.type, taskId: e.taskId, runId: e.runId, msg, time }]);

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
              n.id === e.taskId ? { ...n, data: { ...n.data, status: newStatus } } : n,
            ),
          );
          setExecutionPlan((plan) => {
            if (!plan) return plan;
            return {
              ...plan,
              nodes: plan.nodes.map((n) =>
                n.id === e.taskId ? { ...n, status: newStatus } : n,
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
                n.id === e.taskId ? { ...n, attempt } : n,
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

  const nodesRef = useRef<Node[]>(nodes);
  useEffect(() => { nodesRef.current = nodes; }, [nodes]);
  const edgesRef = useRef<Edge[]>(edges);
  useEffect(() => { edgesRef.current = edges; }, [edges]);

  const syncHistoryMeta = useCallback(() => {
    setHistoryMeta({ canUndo: undoStack.current.length > 0, canRedo: redoStack.current.length > 0 });
  }, []);

  const pushHistory = useCallback((curNodes: Node[], curEdges: Edge[]) => {
    undoStack.current = [...undoStack.current.slice(-29), cloneHistoryEntry(curNodes, curEdges)];
    redoStack.current = [];
    syncHistoryMeta();
  }, [syncHistoryMeta]);

  const deleteTask = useCallback((taskId: string) => {
    pushHistory(nodesRef.current, edgesRef.current);
    setNodes((nds) => nds.filter((node) => node.id !== taskId));
    setEdges((eds) => eds.filter((edge) => edge.source !== taskId && edge.target !== taskId));
    setSelectedNode((node) => (node?.id === taskId ? null : node));
  }, [pushHistory, setNodes, setEdges]);

  const onConnect = useCallback((params: Connection) => {
    if (!canEdit || !params.source || !params.target) return;
    if (!canConnect(params.source, params.target, edgesRef.current)) return;
    pushHistory(nodesRef.current, edgesRef.current);
    setEdges((eds) => {
      if (!canConnect(params.source, params.target, eds)) return eds;
      return addEdge(createStyledEdge({ source: params.source, target: params.target }), eds);
    });
  }, [canEdit, pushHistory, setEdges]);

  const handleToggleDependency = useCallback((sourceId: string, targetId: string, connect: boolean) => {
    if (!canEdit) return;
    if (connect) {
      if (!canConnect(sourceId, targetId, edgesRef.current)) return;
      pushHistory(nodesRef.current, edgesRef.current);
      setEdges((eds) => {
        if (!canConnect(sourceId, targetId, eds)) return eds;
        return addEdge(createStyledEdge({ source: sourceId, target: targetId }), eds);
      });
    } else {
      pushHistory(nodesRef.current, edgesRef.current);
      setEdges((eds) => eds.filter((e) => !(e.source === sourceId && e.target === targetId)));
    }
  }, [canEdit, pushHistory, setEdges]);

  const handleBeforeDelete = useCallback(async ({ nodes: delNodes, edges: delEdges }: { nodes: Node[]; edges: Edge[] }) => {
    if (!canEdit) return false;
    if (delNodes.length > 0 || delEdges.length > 0) {
      pushHistory(nodesRef.current, edgesRef.current);
      if (selectedNode && delNodes.some((n) => n.id === selectedNode.id)) {
        setSelectedNode(null);
      }
    }
    return true;
  }, [canEdit, pushHistory, selectedNode]);

  const onNodeDragStart = useCallback(() => {
    if (!canEdit) return;
    dragStartRef.current = {
      positions: JSON.stringify(nodesRef.current.map((n) => [n.id, Math.round(n.position.x), Math.round(n.position.y)])),
      entry: cloneHistoryEntry(nodesRef.current, edgesRef.current),
    };
  }, [canEdit]);

  const onNodeDragStop = useCallback(() => {
    const start = dragStartRef.current;
    dragStartRef.current = null;
    if (!start || !canEdit) return;
    const after = JSON.stringify(nodesRef.current.map((n) => [n.id, Math.round(n.position.x), Math.round(n.position.y)]));
    if (after !== start.positions) {
      undoStack.current = [...undoStack.current.slice(-29), start.entry];
      redoStack.current = [];
      syncHistoryMeta();
    }
  }, [canEdit, syncHistoryMeta]);

  const beginInspectorEdit = useCallback(() => {
    if (pendingEditBaselineRef.current) return;
    pendingEditBaselineRef.current = {
      snapshot: JSON.stringify(nodesRef.current.map((n) => ({
        id: n.id,
        label: n.data.label,
        description: n.data.description,
        config: n.data.config,
        inputText: n.data.inputText,
        optionsText: n.data.optionsText,
        systemPrompt: n.data.systemPrompt,
        maxRetries: n.data.maxRetries,
        timeoutMs: n.data.timeoutMs,
      }))),
      entry: cloneHistoryEntry(nodesRef.current, edgesRef.current),
    };
  }, []);

  const commitInspectorEdit = useCallback(() => {
    const baseline = pendingEditBaselineRef.current;
    pendingEditBaselineRef.current = null;
    if (!baseline) return;
    const current = JSON.stringify(nodesRef.current.map((n) => ({
      id: n.id,
      label: n.data.label,
      description: n.data.description,
      config: n.data.config,
      inputText: n.data.inputText,
      optionsText: n.data.optionsText,
      systemPrompt: n.data.systemPrompt,
      maxRetries: n.data.maxRetries,
      timeoutMs: n.data.timeoutMs,
    })));
    if (current !== baseline.snapshot) {
      undoStack.current = [...undoStack.current.slice(-29), baseline.entry];
      redoStack.current = [];
      syncHistoryMeta();
    }
  }, [syncHistoryMeta]);

  // Track active edge drag so dropping anywhere on another node rectangle connects cleanly
  const dragOriginRef = useRef<{ nodeId: string; handleType: 'source' | 'target' } | null>(null);
  const hoverNodeElRef = useRef<Element | null>(null);

  const clearHoverHighlight = useCallback(() => {
    if (hoverNodeElRef.current) {
      hoverNodeElRef.current.classList.remove('drop-target-active');
      hoverNodeElRef.current = null;
    }
  }, []);

  const handleDragPointerMove = useCallback((event: PointerEvent | MouseEvent | TouchEvent) => {
    const origin = dragOriginRef.current;
    if (!origin) return;
    const pt = pointerClientXY(event as MouseEvent | TouchEvent);
    if (!pt) return;
    const hoveredId = nodeIdAtPoint(pt.x, pt.y);
    let nextEl: Element | null = null;
    if (hoveredId && hoveredId !== origin.nodeId) {
      const source = origin.handleType === 'source' ? origin.nodeId : hoveredId;
      const target = origin.handleType === 'source' ? hoveredId : origin.nodeId;
      if (canConnect(source, target, edgesRef.current)) {
        nextEl = document.querySelector(`.react-flow__node[data-id="${CSS.escape(hoveredId)}"]`);
      }
    }
    if (hoverNodeElRef.current !== nextEl) {
      clearHoverHighlight();
      if (nextEl) {
        nextEl.classList.add('drop-target-active');
        hoverNodeElRef.current = nextEl;
      }
    }
  }, [clearHoverHighlight]);

  useEffect(() => {
    return () => {
      window.removeEventListener('pointermove', handleDragPointerMove);
      window.removeEventListener('touchmove', handleDragPointerMove);
      clearHoverHighlight();
    };
  }, [handleDragPointerMove, clearHoverHighlight]);

  const onConnectStart: OnConnectStart = useCallback((_event, params) => {
    if (!canEdit || !params.nodeId || (params.handleType !== 'source' && params.handleType !== 'target')) return;
    dragOriginRef.current = { nodeId: params.nodeId, handleType: params.handleType };
    window.addEventListener('pointermove', handleDragPointerMove);
    window.addEventListener('touchmove', handleDragPointerMove);
  }, [canEdit, handleDragPointerMove]);

  const onConnectEnd: OnConnectEnd = useCallback((event, connectionState) => {
    const origin = dragOriginRef.current;
    dragOriginRef.current = null;
    window.removeEventListener('pointermove', handleDragPointerMove);
    window.removeEventListener('touchmove', handleDragPointerMove);
    clearHoverHighlight();

    if (!canEdit || connectionState.isValid || !origin) return;

    const pt = pointerClientXY(event);
    if (!pt) return;
    const droppedNodeId = nodeIdAtPoint(pt.x, pt.y);
    if (!droppedNodeId || droppedNodeId === origin.nodeId) return;

    const source = origin.handleType === 'source' ? origin.nodeId : droppedNodeId;
    const target = origin.handleType === 'source' ? droppedNodeId : origin.nodeId;
    if (!canConnect(source, target, edgesRef.current)) return;
    pushHistory(nodesRef.current, edgesRef.current);
    setEdges((eds) => {
      if (!canConnect(source, target, eds)) return eds;
      return addEdge(createStyledEdge({ source, target }), eds);
    });
  }, [canEdit, clearHoverHighlight, handleDragPointerMove, pushHistory, setEdges]);

  const { getViewport, screenToFlowPosition, fitView } = useReactFlow();

  const computeFitPadding = useCallback((): { top: `${number}px`; right: `${number}px`; bottom: `${number}px`; left: `${number}px` } => {
    const width = canvasWrapRef.current?.clientWidth ?? (typeof window !== 'undefined' ? window.innerWidth : 1200);
    if (width < 640) {
      return { top: '64px', right: '24px', bottom: '56px', left: '24px' };
    }
    return {
      top: '72px',
      right: planOpen && width >= 1024 ? '344px' : '48px',
      bottom: '56px',
      left: '48px',
    };
  }, [planOpen]);

  const computeFitPaddingRef = useRef(computeFitPadding);
  useEffect(() => {
    computeFitPaddingRef.current = computeFitPadding;
  }, [computeFitPadding]);

  const handleUndo = useCallback(() => {
    commitInspectorEdit();
    const prev = undoStack.current.pop();
    if (!prev) return;
    redoStack.current.push(cloneHistoryEntry(nodesRef.current, edgesRef.current));
    setNodes(prev.nodes);
    setEdges(prev.edges);
    setSelectedNode((cur) => (cur ? prev.nodes.find((n) => n.id === cur.id) ?? null : null));
    syncHistoryMeta();
  }, [commitInspectorEdit, setEdges, setNodes, syncHistoryMeta]);

  const handleRedo = useCallback(() => {
    const next = redoStack.current.pop();
    if (!next) return;
    undoStack.current.push(cloneHistoryEntry(nodesRef.current, edgesRef.current));
    setNodes(next.nodes);
    setEdges(next.edges);
    setSelectedNode((cur) => (cur ? next.nodes.find((n) => n.id === cur.id) ?? null : null));
    syncHistoryMeta();
  }, [setEdges, setNodes, syncHistoryMeta]);

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      const tag = (e.target as HTMLElement | null)?.tagName;
      if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || (e.target as HTMLElement | null)?.isContentEditable) return;
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'z') {
        e.preventDefault();
        if (e.shiftKey) handleRedo();
        else handleUndo();
      } else if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'y') {
        e.preventDefault();
        handleRedo();
      } else if (e.key === 'Escape') {
        setContextMenu(null);
      }
    };
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, [handleUndo, handleRedo]);

  const isDirty = useMemo(() => {
    if (!canEdit || !savedLoadedRef.current) return false;
    try {
      const current = normalizeGraphSnapshot(
        savedWorkflowId ?? undefined,
        workflowName,
        workflowDesc,
        workflowSettings,
        nodes,
        edges,
      );
      return current !== savedSnapshot;
    } catch {
      return true;
    }
  }, [canEdit, savedWorkflowId, workflowName, workflowDesc, workflowSettings, nodes, edges, savedSnapshot]);

  const isDirtyRef = useRef(isDirty);
  useEffect(() => { isDirtyRef.current = isDirty; }, [isDirty]);

  useEffect(() => {
    if (!isDirty) return;
    const onBeforeUnload = (e: BeforeUnloadEvent) => {
      e.preventDefault();
      e.returnValue = '';
    };
    window.addEventListener('beforeunload', onBeforeUnload);
    return () => window.removeEventListener('beforeunload', onBeforeUnload);
  }, [isDirty]);

  const handleAutoLayout = useCallback(() => {
    if (!canEdit || nodesRef.current.length === 0) return;
    pushHistory(nodesRef.current, edgesRef.current);
    const posMap = computeAutoLayout(nodesRef.current, edgesRef.current, 376, 170);
    setNodes((nds) => nds.map((n) => ({ ...n, position: posMap.get(n.id) ?? n.position })));
    requestAnimationFrame(() => void fitView({ padding: computeFitPadding(), duration: 250 }));
  }, [canEdit, computeFitPadding, fitView, pushHistory, setNodes]);

  // Refit canvas cleanly when container resizes (e.g. mobile rotation / split pane) (UI-12)
  useEffect(() => {
    const el = canvasWrapRef.current;
    if (!el || typeof ResizeObserver === 'undefined') return;
    let raf = 0;
    const ro = new ResizeObserver(() => {
      cancelAnimationFrame(raf);
      raf = requestAnimationFrame(() => {
        if (nodesRef.current.length > 0) {
          void fitView({ padding: computeFitPadding(), duration: 0 });
        }
      });
    });
    ro.observe(el);
    return () => {
      cancelAnimationFrame(raf);
      ro.disconnect();
    };
  }, [computeFitPadding, fitView]);

  // Enrich bound-agent nodes with effective saved agent provider/model so TaskNode never shows a false "No model" (UI-02)
  const displayNodes = useMemo(() => {
    if (agents.data.length === 0) return nodes;
    const byId = new Map(agents.data.map((a) => [a.id, a]));
    return nodes.map((n) => {
      const bound = isBoundAgentId(n.data.agentId) ? n.data.agentId : '';
      if (!bound) return n;
      const agent = byId.get(bound);
      if (!agent) return n;
      return {
        ...n,
        data: {
          ...n.data,
          provider: agent.provider || n.data.provider || '',
          model: agent.model || n.data.model || '',
        },
      };
    });
  }, [nodes, agents.data]);

  const displayEdges = useMemo(() => {
    const approvalTargets = new Set(nodes.filter((n) => Boolean(n.data.requiresApproval)).map((n) => n.id));
    return edges.map((edge) => {
      if (!approvalTargets.has(edge.target)) return edge;
      return {
        ...edge,
        label: 'Approval',
        labelStyle: { fontSize: 9, fontFamily: 'IBM Plex Mono, monospace', fill: 'var(--warning-text)', fontWeight: 600 },
        labelBgStyle: { fill: 'var(--warning-bg)', stroke: 'var(--gold-border)', strokeWidth: 1 },
        labelBgPadding: [4, 2] as [number, number],
        labelBgBorderRadius: 3,
        markerEnd: { type: MarkerType.ArrowClosed, color: 'var(--gold)' },
        style: { ...edge.style, stroke: 'var(--gold)' },
      };
    });
  }, [edges, nodes]);

  const isFreeSpace = useCallback((cx: number, cy: number, currentNodes: Node[]) => {
    const W = 280;
    const H = 140;
    return currentNodes.every((n) => Math.abs(n.position.x - cx) > W || Math.abs(n.position.y - cy) > H);
  }, []);

  const findSpawnPosition = useCallback((currentNodes: Node[]): { x: number; y: number } => {
    const vp = getViewport();
    const canvasEl = canvasWrapRef.current;
    const w = canvasEl?.clientWidth ?? 900;
    const h = canvasEl?.clientHeight ?? 600;
    const left = (-vp.x) / vp.zoom;
    const top = (-vp.y) / vp.zoom;
    const right = left + w / vp.zoom;
    const bottom = top + h / vp.zoom;

    for (let cy = top + 30; cy < bottom - 30; cy += 150) {
      for (let cx = left + 30; cx < right - 30; cx += 290) {
        if (isFreeSpace(cx, cy, currentNodes)) return { x: cx, y: cy };
      }
    }
    if (currentNodes.length > 0) {
      const maxY = Math.max(...currentNodes.map((n) => n.position.y));
      const last = currentNodes.find((n) => n.position.y === maxY) ?? currentNodes[currentNodes.length - 1];
      return { x: last.position.x, y: last.position.y + 180 };
    }
    const centreFlow = screenToFlowPosition({ x: w / 2, y: h / 2 });
    return { x: centreFlow.x - 130, y: centreFlow.y - 60 };
  }, [getViewport, screenToFlowPosition, isFreeSpace]);

  const addChildNode = useCallback(function addChild(parentId: string) {
    if (!canEdit) return;
    pushHistory(nodesRef.current, edgesRef.current);
    setNodes((nds) => {
      const parent = nds.find((n) => n.id === parentId);
      const baseX = parent ? parent.position.x + 376 : 250;
      let cy = parent ? parent.position.y : 200;
      for (let attempt = 0; attempt < 8; attempt++) {
        if (isFreeSpace(baseX, cy, nds)) break;
        cy += 170;
      }
      const childId = `task-${Date.now()}`;
      const newNode: Node = {
        id: childId,
        type: 'task',
        position: { x: baseX, y: cy },
        data: { ...newTaskData(), onDelete: deleteTask, onAddChild: addChild },
      };
      setEdges((eds) => addEdge(createStyledEdge({ source: parentId, target: childId }), eds));
      return nds.concat(newNode);
    });
  }, [canEdit, deleteTask, isFreeSpace, pushHistory, setEdges, setNodes]);

  const addNode = () => {
    if (!canEdit) return;
    pushHistory(nodesRef.current, edgesRef.current);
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

  const duplicateNode = useCallback((nodeId: string) => {
    if (!canEdit) return;
    const original = nodesRef.current.find((n) => n.id === nodeId);
    if (!original) return;
    pushHistory(nodesRef.current, edgesRef.current);
    const copyId = `task-${Date.now()}`;
    const copyNode: Node = {
      id: copyId,
      type: 'task',
      position: { x: original.position.x + 48, y: original.position.y + 48 },
      data: { ...original.data, label: `${String(original.data.label)} (copy)`, status: 'PENDING', onDelete: deleteTask, onAddChild: addChildNode },
    };
    setNodes((nds) => nds.concat(copyNode));
    setSelectedNode(copyNode);
  }, [addChildNode, canEdit, deleteTask, pushHistory, setNodes]);

  const disconnectNodeEdges = useCallback((nodeId: string) => {
    if (!canEdit) return;
    pushHistory(nodesRef.current, edgesRef.current);
    setEdges((eds) => eds.filter((e) => e.source !== nodeId && e.target !== nodeId));
  }, [canEdit, pushHistory, setEdges]);

  const deleteEdgeById = useCallback((edgeId: string) => {
    if (!canEdit) return;
    pushHistory(nodesRef.current, edgesRef.current);
    setEdges((eds) => eds.filter((e) => e.id !== edgeId));
  }, [canEdit, pushHistory, setEdges]);

  const loadWorkflow = useCallback(async (wfId: string) => {
    workflowRequest.current?.abort();
    const request = new AbortController();
    workflowRequest.current = request;
    setLoadError(null);
    savedLoadedRef.current = false;
    try {
      const { data: wf } = await api.get<Workflow>(`/workflows/${encodeURIComponent(wfId)}`, { signal: request.signal });
      if (request.signal.aborted) return;
      const settings: WorkflowSettings = { timeoutMs: (wf.timeout ?? 0) / 1_000_000, failurePolicy: wf.failurePolicy };
      setWorkflowSettings(settings);
      setWorkflowName(wf.name);
      setWorkflowDesc(wf.description);

      const taskMap = wf.tasks || {};
      const taskArray = Object.values(taskMap);

      const preliminaryNodes: Node[] = taskArray.map((task) => {
        const bound = isBoundAgentId(task.agentId) ? task.agentId : '';
        const hasLegacyAgentOverride = Boolean(bound && (task.provider || task.model));
        return {
          id: task.id as string,
          type: 'task',
          position: { x: 0, y: 0 },
          data: {
            label: task.name,
            description: task.description,
            status: task.status || 'PENDING',
            config: task.input ?? {},
            agentId: bound,
            provider: task.provider || '',
            model: task.model || '',
            hasLegacyAgentOverride,
            systemPrompt: ((task.input as Record<string, unknown>)?.system_prompt as string) || '',
            maxRetries: Number(
              (task.retryPolicy as Record<string, unknown> | undefined)?.maxRetries ??
              (task.retryPolicy as Record<string, unknown> | undefined)?.MaxRetries ??
              0,
            ),
            timeoutMs: (task.timeout ?? 0) / 1_000_000,
            failurePolicy: task.failurePolicy,
            outputSchema: task.outputSchema,
            options: task.options,
            requiresApproval: Boolean(task.requiresApproval),
            onDelete: canEdit ? deleteTask : undefined,
            onAddChild: canEdit ? addChildNode : undefined,
          },
        };
      });

      const newEdges: Edge[] = [];
      taskArray.forEach((task) => {
        const deps = (task.dependencies as string[]) || [];
        deps.forEach((depId) => {
          newEdges.push(createStyledEdge({ source: depId, target: task.id as string }));
        });
      });

      const posMap = computeAutoLayout(preliminaryNodes, newEdges, 376, 170);
      const newNodes = preliminaryNodes.map((n) => ({
        ...n,
        position: posMap.get(n.id) ?? n.position,
      }));

      const snapshot = normalizeGraphSnapshot(wf.id, wf.name, wf.description, settings, newNodes, newEdges);
      savedLoadedRef.current = true;
      setSavedSnapshot(snapshot);
      undoStack.current = [];
      redoStack.current = [];
      syncHistoryMeta();
      setNodes(newNodes);
      setEdges(newEdges);
      requestAnimationFrame(() => void fitView({ padding: computeFitPaddingRef.current(), duration: 0 }));
      void loadExecutionPlan(wfId);
    } catch (error: unknown) {
      if (request.signal.aborted) return;
      const msg = error instanceof Error ? error.message : 'Failed to load workflow';
      setLoadError(msg);
      console.error('Failed to load workflow:', error);
    }
  }, [addChildNode, canEdit, deleteTask, fitView, loadExecutionPlan, setEdges, setNodes, syncHistoryMeta]);

  useEffect(() => {
    void fetchProviders();
    void fetchAgents();
    if (savedWorkflowId) void loadWorkflow(savedWorkflowId);
    return () => {
      workflowRequest.current?.abort();
      planRequest.current?.abort();
      resultRequest.current?.abort();
    };
  }, [savedWorkflowId, fetchProviders, fetchAgents, loadWorkflow]);

  const onNodeClick = async (_: React.MouseEvent, node: Node) => {
    commitInspectorEdit();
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

  const updateNodeData = useCallback((nodeId: string, newData: Record<string, unknown>, recordHistory = false) => {
    if (recordHistory) {
      pushHistory(nodesRef.current, edgesRef.current);
    }
    setNodes((nds) =>
      nds.map((node) => (node.id === nodeId ? { ...node, data: { ...node.data, ...newData } } : node)),
    );
    setSelectedNode((prev) => {
      if (!prev || prev.id !== nodeId) return prev;
      return { ...prev, data: { ...prev.data, ...newData } };
    });
  }, [pushHistory, setNodes]);

  const buildPayload = useCallback(() => workflowPayload(
    savedWorkflowId ?? undefined, workflowName, workflowDesc, workflowSettings, nodesRef.current, edgesRef.current,
  ), [savedWorkflowId, workflowName, workflowDesc, workflowSettings]);

  const saveWorkflow = useCallback(async (): Promise<boolean> => {
    commitInspectorEdit();
    if (!canEdit) {
      setSaveError('Your role is read-only for workflow authoring.');
      return false;
    }
    if (workflowName.trim() === '') {
      setSaveError('Workflow name is required.');
      return false;
    }
    setIsSaving(true);
    setSaveError(null);
    try {
      const payload = buildPayload();
      const snapshot = normalizeGraphSnapshot(
        savedWorkflowId ?? undefined,
        workflowName,
        workflowDesc,
        workflowSettings,
        nodesRef.current,
        edgesRef.current,
      );
      if (!savedWorkflowId) {
        const { data } = await api.post<Workflow>('/workflows', payload);
        bypassGuardRef.current = true;
        savedLoadedRef.current = true;
        setSavedSnapshot(snapshot);
        setLastSavedAt(new Date().toLocaleTimeString());
        toast.success('Workflow saved.');
        navigate(`/workflows/${encodeURIComponent(data.id)}`, { replace: true });
      } else {
        await api.put(`/workflows/${encodeURIComponent(savedWorkflowId)}`, payload);
        setSavedSnapshot(snapshot);
        setNodes((nds) => nds.map((n) => (n.data.hasLegacyAgentOverride ? { ...n, data: { ...n.data, hasLegacyAgentOverride: false } } : n)));
        setSelectedNode((cur) => (cur?.data.hasLegacyAgentOverride ? { ...cur, data: { ...cur.data, hasLegacyAgentOverride: false } } : cur));
        setLastSavedAt(new Date().toLocaleTimeString());
        toast.success('Workflow changes saved.');
        await loadExecutionPlan(savedWorkflowId);
      }
      return true;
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
      return false;
    } finally {
      setIsSaving(false);
    }
  }, [buildPayload, canEdit, commitInspectorEdit, loadExecutionPlan, navigate, savedWorkflowId, setNodes, workflowDesc, workflowName, workflowSettings]);

  // Register dirty-navigation guard (UI-01)
  useEffect(() => {
    registerGuard({
      isDirty: () => !bypassGuardRef.current && isDirtyRef.current,
      save: saveWorkflow,
      discard: () => {
        bypassGuardRef.current = true;
      },
    });
    return () => registerGuard(null);
  }, [registerGuard, saveWorkflow]);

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
    if (isDirty) {
      setSaveError('Save your changes before executing.');
      return;
    }
    setIsExecuting(true);
    setSaveError(null);
    setLastRunId(null);
    setLastRunStatus(null);
    setExecLogs([]);
    setShowExecPanel(true);

    try {
      const { data } = await api.post<{ runId?: string; status?: string }>(`/workflows/${encodeURIComponent(savedWorkflowId)}/execute`, {});
      const status = data?.status ?? 'QUEUED';
      if (data?.runId) setLastRunId(data.runId);
      setLastRunStatus(status);
      toast.success(
        status === 'QUEUED'
          ? 'Workflow execution queued.'
          : 'Workflow execution started.',
        data?.runId ? { label: 'Open run', to: `/executions?run=${encodeURIComponent(data.runId)}` } : undefined,
      );
    } catch (error: unknown) {
      const msg = error instanceof Error ? error.message : 'The server could not start this workflow.';
      setSaveError(msg);
      toast.error(`Execution failed: ${msg}`);
    }
    await loadExecutionPlan(savedWorkflowId);
    setIsExecuting(false);
  };

  return (
    <div className="flex-1 min-h-[540px] h-full w-full flex flex-col">
      {/* Studio Sub-Toolbar */}
      <div className="min-h-13 border-b border-border bg-card/90 backdrop-blur-md px-3 sm:px-6 py-2 flex flex-wrap items-center justify-between gap-2 sm:gap-3 z-10 shrink-0 shadow-[0_4px_14px_-10px_rgba(25,23,20,0.22)]">
        <div className="flex items-center gap-2 min-w-0 max-w-full">
          <button
            type="button"
            onClick={() => confirmLeave(() => navigate('/workflows'))}
            aria-label="Back to workflows"
            className="p-1.5 hover:bg-secondary rounded-md border border-border-strong/80 bg-background text-muted-foreground hover:text-foreground transition-colors shadow-2xs shrink-0"
          >
            <ArrowLeft size={14} />
          </button>
          <h1 className="sr-only">Workflow Builder: {workflowName || 'Untitled Workflow'}</h1>
          <label htmlFor="workflow-title-input" className="sr-only">Workflow name</label>
          <input
            id="workflow-title-input"
            disabled={!canEdit}
            value={workflowName}
            onChange={(e) => setWorkflowName(e.target.value)}
            className="bg-transparent font-display text-lg sm:text-xl font-medium text-foreground focus:outline-none focus:bg-background focus:ring-1 focus:ring-primary rounded-sm px-2 py-0.5 w-[170px] sm:w-[260px] disabled:opacity-80"
            placeholder="Workflow Name"
          />
          <span className="hidden sm:inline-block font-mono text-[10px] uppercase tracking-[0.1em] text-warning-text bg-gold-soft border border-gold-border px-2 py-0.5 rounded-sm truncate max-w-[160px]">
            {savedWorkflowId && id !== 'new' ? savedWorkflowId : 'Draft'}
          </span>
          {!canEdit && (
            <span className="inline-flex items-center gap-1 font-mono text-[10px] uppercase tracking-wider px-2 py-0.5 rounded-sm border border-border bg-secondary text-muted-foreground">
              <Eye size={11} /> Read-only
            </span>
          )}
          {isDirty && (
            <span className="inline-flex items-center gap-1.5 font-mono text-[10px] uppercase tracking-wider text-warning-text">
              <span className="w-1.5 h-1.5 rounded-full bg-gold animate-pulse" aria-hidden="true" />
              Unsaved
            </span>
          )}
          {!isDirty && lastSavedAt && (
            <span role="status" className="font-mono text-[10px] text-success-text inline-flex items-center gap-1">
              <CheckCircle2 size={11} />
              <span className="sm:hidden">Saved</span>
              <span className="hidden sm:inline">Saved {lastSavedAt}</span>
            </span>
          )}
        </div>

        <div className="flex flex-wrap items-center gap-1.5 sm:gap-2 max-w-full">
          {canEdit && (
            <div className="inline-flex items-center rounded-md border border-border bg-background overflow-hidden">
              <button
                type="button"
                onClick={handleUndo}
                disabled={!historyMeta.canUndo}
                title="Undo (⌘Z / Ctrl+Z)"
                aria-label="Undo"
                className="p-1.5 text-muted-foreground hover:text-foreground hover:bg-secondary disabled:opacity-35 transition-colors"
              >
                <Undo2 size={13} />
              </button>
              <button
                type="button"
                onClick={handleRedo}
                disabled={!historyMeta.canRedo}
                title="Redo (⌘⇧Z / Ctrl+Y)"
                aria-label="Redo"
                className="p-1.5 border-l border-border text-muted-foreground hover:text-foreground hover:bg-secondary disabled:opacity-35 transition-colors"
              >
                <Redo2 size={13} />
              </button>
              <button
                type="button"
                onClick={handleAutoLayout}
                disabled={nodes.length === 0}
                title="Auto-layout left to right"
                aria-label="Auto-layout"
                className="p-1.5 border-l border-border text-muted-foreground hover:text-foreground hover:bg-secondary disabled:opacity-35 transition-colors"
              >
                <LayoutGrid size={13} />
              </button>
            </div>
          )}
          {saveError && (
            <div role="alert" className="flex items-center gap-1.5 text-xs text-danger-text bg-danger-bg border border-danger-border rounded-md px-2.5 py-1 max-w-[260px]">
              <AlertCircle size={12} className="shrink-0" />
              <span className="truncate">{saveError}</span>
            </div>
          )}
          {validationBanner && (
            <div
              role="status"
              className={cn(
                'flex items-center gap-1.5 text-xs rounded-md px-2.5 py-1 border max-w-[280px] font-medium',
                validationBanner.ok
                  ? 'text-success-text bg-success-bg border-success-border'
                  : 'text-danger-text bg-danger-bg border-danger-border',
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
          {canValidate && (
            <button
              type="button"
              onClick={() => void handleValidate()}
              disabled={isValidating || isExecuting}
              className="flex items-center gap-1.5 px-2.5 sm:px-3 py-1.5 rounded-md border border-border text-xs font-medium hover:bg-secondary transition-colors disabled:opacity-50"
            >
              {isValidating ? <Loader2 size={14} className="animate-spin" /> : <ShieldCheck size={14} />}
              Validate
            </button>
          )}
          {canEdit && savedWorkflowId && id !== 'new' && (
            <button
              type="button"
              onClick={() => {
                setPkgId(`${savedWorkflowId}-tpl`);
                setPkgName(workflowName);
                setPkgDesc(workflowDesc);
                setPkgError('');
                setShowPackageModal(true);
              }}
              className="hidden sm:flex items-center gap-1.5 px-3 py-1.5 rounded-md border border-border text-xs font-medium hover:bg-secondary transition-colors"
            >
              <Package size={14} />
              Package as Template
            </button>
          )}
          {canEdit && (
            <button
              type="button"
              onClick={() => void saveWorkflow()}
              disabled={isSaving || isExecuting}
              className="flex items-center gap-1.5 px-2.5 sm:px-3 py-1.5 rounded-md border border-border text-xs font-medium hover:bg-secondary transition-colors disabled:opacity-50"
            >
              {isSaving ? <Loader2 size={14} className="animate-spin" /> : <Save size={14} />}
              {isSaving ? 'Saving...' : 'Save Workflow'}
            </button>
          )}
          {canExecute && (
            <>
              <div className="hidden sm:block w-px h-4 bg-border mx-0.5" />
              <button
                type="button"
                onClick={() => void handleExecute()}
                disabled={isExecuting || !savedWorkflowId || id === 'new'}
                className="btn-primary flex items-center gap-1.5 px-3 sm:px-3.5 py-1.5 rounded-md bg-primary text-primary-foreground text-xs font-medium hover:bg-primary-hover transition-all disabled:opacity-50"
                title={(!savedWorkflowId || id === 'new') ? 'Save the workflow first' : 'Execute workflow'}
              >
                {isExecuting ? <Loader2 size={14} className="animate-spin" /> : <Play size={14} />}
                {isExecuting ? 'Executing...' : 'Execute'}
              </button>
            </>
          )}
        </div>
      </div>

      {!canEdit && !savedWorkflowId && (
        <div role="note" className="bg-muted/50 border-b border-border px-4 py-3 text-xs text-muted-foreground flex flex-wrap items-center justify-between gap-2">
          <span>Your role ({role || 'reader'}) does not have permission to create or edit workflows.</span>
          <Link to="/workflows" className="text-primary font-medium hover:underline">Back to workflows</Link>
        </div>
      )}

      {loadError && (
        <div role="alert" className="bg-danger-bg border-b border-danger-border px-4 py-2 flex items-center gap-2 text-danger-text text-xs">
          <AlertCircle size={14} />
          <span>{loadError}</span>
          <button type="button" onClick={() => id && void loadWorkflow(id)} className="ml-auto font-medium hover:underline">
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
            <h2 className="font-semibold text-base flex items-center gap-2">
              <Package size={16} className="text-primary" /> Package as Template
            </h2>
            <p className="text-xs text-muted-foreground">
              Creates a reusable, credential-free template version with this workflow and its referenced agents and skills.
            </p>
            {pkgError && <p role="alert" className="text-xs text-danger-text">{pkgError}</p>}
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

      {/* Full-Bleed Architectural Studio Canvas */}
      <div className="flex-1 flex overflow-hidden relative min-w-0">
        <div ref={canvasWrapRef} className="flex-1 relative drafting-canvas min-w-0">
          <ReactFlow
            nodes={displayNodes}
            edges={displayEdges}
            onNodesChange={onNodesChange}
            onEdgesChange={onEdgesChange}
            onBeforeDelete={handleBeforeDelete}
            onNodeDragStart={onNodeDragStart}
            onNodeDragStop={onNodeDragStop}
            onConnect={onConnect}
            onConnectStart={onConnectStart}
            onConnectEnd={onConnectEnd}
            nodesDraggable={canEdit}
            nodesConnectable={canEdit}
            elementsSelectable
            isValidConnection={(connection) => canEdit && canConnect(connection.source, connection.target, edges)}
            onNodeClick={(e, node) => { setContextMenu(null); void onNodeClick(e, node); }}
            onEdgeClick={() => { setContextMenu(null); setSelectedNode(null); }}
            onPaneClick={() => { setContextMenu(null); setSelectedNode(null); }}
            onNodeContextMenu={(e, node) => {
              if (!canEdit) return;
              e.preventDefault();
              setContextMenu({ kind: 'node', id: node.id, x: e.clientX, y: e.clientY });
            }}
            onEdgeContextMenu={(e, edge) => {
              if (!canEdit) return;
              e.preventDefault();
              setContextMenu({ kind: 'edge', id: edge.id, x: e.clientX, y: e.clientY });
            }}
            deleteKeyCode={canEdit ? ['Backspace', 'Delete'] : null}
            nodeTypes={nodeTypes as never}
            defaultEdgeOptions={{
              type: 'smoothstep',
              animated: true,
              selectable: true,
              deletable: canEdit,
              interactionWidth: 24,
              markerEnd: { type: MarkerType.ArrowClosed, color: 'var(--color-primary)' },
              style: { stroke: 'var(--color-primary)', strokeWidth: 2 },
            }}
            fitView
            fitViewOptions={{ padding: computeFitPadding() }}
            minZoom={0.2}
            maxZoom={1.5}
            connectionMode={ConnectionMode.Strict}
            connectionRadius={28}
            connectionLineStyle={{ stroke: 'var(--primary)', strokeWidth: 2 }}
          >
            <Background color="transparent" gap={32} variant={BackgroundVariant.Dots} />
            <Controls className="!mb-4 !ml-3 sm:!mb-5 sm:!ml-5" />
            {showMiniMap && !isCompact && (
              <MiniMap
                className="!mb-5 !mr-5 !rounded-md !border !border-border-strong !bg-card/90 !shadow-[var(--shadow-card)]"
                nodeColor="var(--primary)"
                maskColor="color-mix(in srgb, var(--background) 68%, transparent)"
              />
            )}
            <Panel position="top-left" className="!mt-3 !ml-3 sm:!mt-4 sm:!ml-4 flex items-center gap-2">
              {canEdit && (
                <button
                  type="button"
                  onClick={addNode}
                  className="flex items-center gap-1.5 bg-card/95 backdrop-blur-md border border-border-strong shadow-[var(--shadow-card)] px-3 py-2 rounded-md text-xs font-medium text-foreground hover:border-primary/60 hover:shadow-[var(--shadow-card-hover)] transition-all"
                >
                  <Plus size={14} className="text-primary" />
                  Add Task Node
                </button>
              )}
              {!isCompact && (
                <button
                  type="button"
                  onClick={() => setShowMiniMap((v) => !v)}
                  aria-pressed={showMiniMap}
                  className={cn(
                    'flex items-center gap-1.5 backdrop-blur-md border shadow-[var(--shadow-card)] px-2.5 py-2 rounded-md text-xs font-medium transition-all',
                    showMiniMap
                      ? 'bg-accent border-primary/40 text-primary'
                      : 'bg-card/95 border-border-strong text-muted-foreground hover:text-foreground',
                  )}
                  title="Toggle minimap"
                >
                  <MapIcon size={13} />
                  Map
                </button>
              )}
            </Panel>
            <Panel position="top-right" className="!mt-3 !mr-3 sm:!mt-4 sm:!mr-4">
              {!planOpen ? (
                <button
                  type="button"
                  onClick={() => setPlanOpen(true)}
                  aria-expanded={false}
                  className="inline-flex items-center gap-1.5 rounded-md border border-border-strong bg-card/95 backdrop-blur-md px-2.5 sm:px-3 py-2 text-xs font-mono uppercase tracking-[0.08em] font-semibold text-foreground shadow-[var(--shadow-card)] hover:border-primary/50 transition-all"
                >
                  <GitBranch size={13} className="text-primary" />
                  <span className="hidden sm:inline">Execution Plan</span>
                  <span className="sm:hidden">Plan</span>
                  <ChevronRight size={13} className="text-muted-foreground rotate-180" />
                </button>
              ) : (
                <div className="w-[min(306px,calc(100vw-2rem))] max-h-[min(440px,60vh)] overflow-y-auto rounded-md border border-border-strong bg-card/95 backdrop-blur-md shadow-[var(--shadow-elevated)]">
                  <div className="flex items-center justify-between border-b border-border bg-secondary/55 px-3.5 py-2.5">
                    <div className="flex items-center gap-2 font-mono text-[10.5px] uppercase tracking-[0.1em] font-semibold text-foreground">
                      <GitBranch size={13} className="text-primary" />
                      Execution Plan
                    </div>
                    <div className="flex items-center gap-1.5">
                      {executionPlan && (
                        <span className="font-mono text-[10px] text-muted-foreground bg-card border border-border px-1.5 py-0.5 rounded-sm tabular-nums">
                          {executionPlan.nodes.length} tasks / {executionPlan.edges.length} deps
                        </span>
                      )}
                      <button
                        type="button"
                        onClick={() => setPlanOpen(false)}
                        aria-label="Collapse Execution Plan"
                        className="p-0.5 rounded-sm text-muted-foreground hover:text-foreground hover:bg-card transition-colors"
                      >
                        <ChevronDown size={13} className="-rotate-90" />
                      </button>
                    </div>
                  </div>
                  <div className="p-3.5">
                    {planError ? (
                      <div className="rounded-md border border-danger-border bg-danger-bg p-2.5 text-xs text-danger-text">
                        {planError}
                      </div>
                    ) : !savedWorkflowId || id === 'new' ? (
                      <div className="text-xs text-muted-foreground">Save the workflow to compile its plan.</div>
                    ) : !executionPlan ? (
                      <div className="flex items-center gap-2 text-xs text-muted-foreground">
                        <Loader2 size={12} className="animate-spin text-primary" />
                        Loading plan...
                      </div>
                    ) : executionPlan.stages.length === 0 ? (
                      <div className="text-xs text-muted-foreground">No executable stages. Add at least one task.</div>
                    ) : (
                      <div className="space-y-3.5">
                        {executionPlan.stages.map((stage) => (
                          <div key={stage.level} className="space-y-1.5">
                            <div className="flex items-center gap-2 font-mono text-[10px] font-semibold uppercase tracking-[0.14em] text-warning-text">
                              <span className="w-2 h-px bg-gold inline-block" aria-hidden="true" />
                              Stage {stage.level + 1}
                            </div>
                            <div className="space-y-1.5">
                              {stage.taskIds.map((taskId) => {
                                const task = executionPlan.nodes.find((n) => n.id === taskId);
                                const status = (task?.status || 'PENDING').toUpperCase();
                                const shortStatus = status === 'WAITING_FOR_APPROVAL' ? 'AWAITING' : status;
                                const statusClass =
                                  status === 'COMPLETED' ? 'bg-success-bg text-success-text border-success-border'
                                  : status === 'RUNNING' ? 'bg-info-bg text-info-text border-info-border'
                                  : status === 'FAILED' ? 'bg-danger-bg text-danger-text border-danger-border'
                                  : status === 'WAITING_FOR_APPROVAL' ? 'bg-warning-bg text-warning-text border-warning-border'
                                  : 'bg-neutral-bg text-neutral-text border-neutral-border';
                                const spineClass =
                                  status === 'COMPLETED' ? 'border-l-success-text'
                                  : status === 'RUNNING' ? 'border-l-info-text'
                                  : status === 'FAILED' ? 'border-l-danger-text'
                                  : status === 'WAITING_FOR_APPROVAL' ? 'border-l-warning-text'
                                  : 'border-l-border-strong';
                                return (
                                  <button
                                    key={taskId}
                                    type="button"
                                    onClick={() => {
                                      const target = nodesRef.current.find((n) => n.id === taskId);
                                      if (target) {
                                        setSelectedNode(target);
                                        if (isCompact) setPlanOpen(false);
                                      }
                                    }}
                                    className={cn('w-full text-left flex items-center justify-between gap-2 rounded-sm border border-l-[3px] border-border bg-background/80 hover:bg-secondary/60 px-2.5 py-2 shadow-2xs transition-colors', spineClass)}
                                  >
                                    <div className="min-w-0">
                                      <div className="truncate text-xs font-medium text-foreground">{task?.name || taskId}</div>
                                      <div className="truncate font-mono text-[10px] text-muted-foreground">
                                        {taskId}
                                        {task?.maxRetries ? ` · retries ${task.attempt}/${task.maxRetries}` : ''}
                                        {task?.requiresApproval ? ' · approval' : ''}
                                      </div>
                                    </div>
                                    <span title={status} className={cn('shrink-0 rounded-sm border px-1.5 py-0.5 font-mono text-[9.5px] font-semibold uppercase tracking-wide', statusClass)}>
                                      {shortStatus}
                                    </span>
                                  </button>
                                );
                              })}
                            </div>
                          </div>
                        ))}
                      </div>
                    )}
                  </div>
                </div>
              )}
            </Panel>
          </ReactFlow>

          {nodes.length === 0 && !loadError && (
            <div className="pointer-events-none absolute inset-0 flex items-center justify-center p-6">
              <div className="pointer-events-auto editorial-card-static p-6 max-w-sm text-center space-y-3 bg-card/95 backdrop-blur-sm">
                <div className="w-10 h-10 mx-auto rounded-md border border-border-strong bg-accent text-primary flex items-center justify-center">
                  <GitBranch size={18} />
                </div>
                <h2 className="font-display text-xl font-medium text-foreground">
                  {canEdit ? 'Start your workflow' : 'Empty workflow'}
                </h2>
                <p className="text-xs text-muted-foreground leading-relaxed">
                  {canEdit
                    ? 'Add a task node to begin composing a DAG, or instantiate a reusable template.'
                    : 'This workflow does not contain any tasks yet.'}
                </p>
                {canEdit && (
                  <div className="flex flex-wrap items-center justify-center gap-2 pt-1">
                    <button
                      type="button"
                      onClick={addNode}
                      className="btn-primary inline-flex items-center gap-1.5 h-8 px-3.5 rounded-md bg-primary text-primary-foreground text-xs font-medium hover:bg-primary-hover transition-all"
                    >
                      <Plus size={13} /> Add first task
                    </button>
                    <Link
                      to="/templates"
                      className="inline-flex items-center gap-1.5 h-8 px-3 rounded-md border border-border-strong bg-background text-xs font-medium text-foreground hover:bg-secondary transition-colors"
                    >
                      <Package size={13} /> Templates
                    </Link>
                  </div>
                )}
              </div>
            </div>
          )}

          {contextMenu && canEdit && (
            <div
              role="menu"
              style={{ left: Math.min(contextMenu.x, window.innerWidth - 200), top: Math.min(contextMenu.y, window.innerHeight - 180) }}
              className="fixed z-[120] w-48 rounded-md border border-border-strong bg-popover shadow-[var(--shadow-elevated)] py-1 text-xs"
              onMouseLeave={() => setContextMenu(null)}
            >
              {contextMenu.kind === 'node' ? (
                <>
                  <button type="button" role="menuitem" onClick={() => { addChildNode(contextMenu.id); setContextMenu(null); }} className="w-full px-3 py-2 text-left flex items-center gap-2 hover:bg-secondary transition-colors">
                    <Plus size={13} className="text-primary" /> Add child task
                  </button>
                  <button type="button" role="menuitem" onClick={() => { duplicateNode(contextMenu.id); setContextMenu(null); }} className="w-full px-3 py-2 text-left flex items-center gap-2 hover:bg-secondary transition-colors">
                    <Copy size={13} className="text-muted-foreground" /> Duplicate task
                  </button>
                  <button type="button" role="menuitem" onClick={() => { disconnectNodeEdges(contextMenu.id); setContextMenu(null); }} className="w-full px-3 py-2 text-left flex items-center gap-2 hover:bg-secondary transition-colors">
                    <Unlink size={13} className="text-muted-foreground" /> Disconnect edges
                  </button>
                  <div className="my-1 border-t border-border" />
                  <button type="button" role="menuitem" onClick={() => { deleteTask(contextMenu.id); setContextMenu(null); }} className="w-full px-3 py-2 text-left flex items-center gap-2 text-danger-text hover:bg-danger-bg transition-colors">
                    <Trash2 size={13} /> Delete task
                  </button>
                </>
              ) : (
                <button type="button" role="menuitem" onClick={() => { deleteEdgeById(contextMenu.id); setContextMenu(null); }} className="w-full px-3 py-2 text-left flex items-center gap-2 text-danger-text hover:bg-danger-bg transition-colors">
                  <Trash2 size={13} /> Delete edge
                </button>
              )}
            </div>
          )}
        </div>

        {/* Execution Log Panel (overlay sheet on compact viewports) */}
        {showExecPanel && (
          <aside className="fixed inset-y-0 right-0 w-full max-w-[340px] lg:static lg:w-[340px] border-l border-border bg-card flex flex-col shrink-0 z-30 lg:z-10 shadow-xl lg:shadow-none">
            <div className="h-12 border-b border-border flex items-center justify-between px-4 shrink-0 bg-muted/30">
              <div className="flex items-center gap-2 min-w-0">
                <Terminal size={14} className="text-muted-foreground shrink-0" />
                <h2 className="font-semibold text-sm truncate">Execution Log</h2>
                {lastRunStatus && (
                  <span className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
                    {lastRunStatus}
                  </span>
                )}
              </div>
              <button
                type="button"
                aria-label="Close execution log"
                onClick={() => setShowExecPanel(false)}
                className="text-muted-foreground hover:text-foreground p-1 rounded hover:bg-secondary text-xs"
              >
                ✕
              </button>
            </div>
            <div className="flex-1 overflow-y-auto p-3 space-y-2 font-mono text-[11px]">
              {execLogs.length === 0 ? (
                <div className="text-muted-foreground text-center py-8 text-xs font-sans">
                  <Loader2 size={16} className="animate-spin mx-auto mb-2" />
                  {lastRunStatus === 'QUEUED' ? 'Run queued — waiting to start…' : 'Waiting for events…'}
                </div>
              ) : (
                execLogs.map((log, i) => {
                  const isError = log.type.includes('FAILED');
                  const isOk = log.type.includes('COMPLETED');
                  const isRunning = log.type.includes('STARTED');
                  return (
                    <div
                      key={i}
                      className={cn(
                        'flex gap-2 items-start p-2 rounded-md text-[11px] border',
                        isError ? 'bg-danger-bg border-danger-border text-danger-text'
                        : isOk ? 'bg-success-bg border-success-border text-success-text'
                        : isRunning ? 'bg-info-bg border-info-border text-info-text'
                        : 'bg-muted/35 border-border text-muted-foreground',
                      )}
                    >
                      <span className="shrink-0 opacity-75">{log.time}</span>
                      <span className="break-all">{log.msg}</span>
                    </div>
                  );
                })
              )}
              <div ref={logsEndRef} />
            </div>
          </aside>
        )}

        {/* Task Properties Inspector (extracted component) */}
        {selectedNode && (
          <TaskInspector
            key={selectedNode.id}
            selectedNode={selectedNode}
            allNodes={nodes}
            edges={edges}
            agents={agents.data}
            providers={providers.data}
            activeTab={activeTab}
            onTabChange={setActiveTab}
            selectedTaskResult={selectedTaskResult}
            canEdit={canEdit}
            onClose={() => setSelectedNode(null)}
            onBeginEdit={beginInspectorEdit}
            onUpdateData={updateNodeData}
            onCommitEdit={commitInspectorEdit}
            onToggleDependency={handleToggleDependency}
            onDeleteTask={deleteTask}
          />
        )}
      </div>
    </div>
  );
}
