import { create } from 'zustand';
import type { Workflow, Provider, Agent, Artifact } from '@/types';
import api from '@/api/client';
import { toast } from '@/store/useToastStore';

// Per-resource slice to avoid cross-page loading/error state bleed
interface ResourceState<T> {
  data: T[];
  isLoading: boolean;
  error: string | null;
}

interface TokenUsage {
  totalPromptTokens: number;
  totalCompletionTokens: number;
  totalTokens: number;
  byModel: { model: string; promptTokens: number; completionTokens: number; totalTokens: number }[];
}

interface OperationalAlert {
  code: string;
  severity: 'info' | 'warning' | 'critical';
  message: string;
  count: number;
  updatedAt: string;
}

interface BudgetSummary {
  policy: {
    maxConcurrentRuns: number;
    maxTokensPerDay: number;
    maxSpendUsdMicros: number;
  };
  day: string;
  activeRuns: number;
  usedTokens: number;
  reservedTokens: number;
  usedUsdMicros: number;
  reservedUsdMicros: number;
  unpricedCalls: number;
}

interface MetricsData {
  workspaceId?: string;
  droppedLiveEvents?: number;
  unpricedCalls?: number;
  unpricedModels?: string[];
  budget?: BudgetSummary;
  alerts?: OperationalAlert[];
  tokenUsage?: TokenUsage;
  activeWorkflows: number;
  completedWorkflows: number;
  failedWorkflows: number;
  pendingWorkflows: number;
  totalWorkflows: number;
  catalogAgents?: number;
  tasksInQueue: number;
  queueCounts: Record<'PENDING' | 'RUNNING' | 'WAITING_FOR_APPROVAL', number>;
  providersOnline: number;
  providers: Provider[];
}

interface WorkflowState {
  // Per-resource slices
  workflows: ResourceState<Workflow>;
  providers: ResourceState<Provider>;
  agents: ResourceState<Agent>;
  artifacts: ResourceState<Artifact>;
  metrics: MetricsData | null;
  metricsLoading: boolean;
  metricsError: string | null;
  metricsLastUpdated: string | null;

  // Actions
  fetchWorkflows: () => Promise<void>;
  fetchProviders: () => Promise<void>;
  fetchAgents: () => Promise<void>;
  fetchArtifacts: () => Promise<void>;
  fetchMetrics: (signal?: AbortSignal) => Promise<void>;
  createWorkflow: (workflow: Record<string, unknown>) => Promise<Workflow | null>;
  deleteWorkflow: (id: string) => Promise<boolean>;
  executeWorkflow: (id: string) => Promise<boolean>;
}

const emptyResource = <T>(): ResourceState<T> => ({
  data: [],
  isLoading: false,
  error: null,
});

// Shared in-flight promise so shell + Dashboard share one /metrics request (UI-22)
let inflightMetrics: Promise<void> | null = null;

export const useWorkflowStore = create<WorkflowState>((set, get) => ({
  workflows: emptyResource<Workflow>(),
  providers: emptyResource<Provider>(),
  agents: emptyResource<Agent>(),
  artifacts: emptyResource<Artifact>(),
  metrics: null,
  metricsLoading: false,
  metricsError: null,
  metricsLastUpdated: null,

  fetchWorkflows: async () => {
    set((s) => ({ workflows: { ...s.workflows, isLoading: true, error: null } }));
    try {
      const response = await api.get<{ items: Workflow[] }>('/workflows', { params: { limit: 50 } });
      set({ workflows: { data: response.data.items, isLoading: false, error: null } });
    } catch (error: unknown) {
      const msg = extractErrorMessage(error);
      set((s) => ({ workflows: { ...s.workflows, isLoading: false, error: msg } }));
    }
  },

  fetchProviders: async () => {
    set((s) => ({ providers: { ...s.providers, isLoading: true, error: null } }));
    try {
      const response = await api.get('/meta/providers');
      set({ providers: { data: response.data ?? [], isLoading: false, error: null } });
    } catch (error: unknown) {
      const msg = extractErrorMessage(error);
      set((s) => ({ providers: { ...s.providers, isLoading: false, error: msg } }));
    }
  },

  fetchAgents: async () => {
    set((s) => ({ agents: { ...s.agents, isLoading: true, error: null } }));
    try {
      const response = await api.get('/agents');
      set({ agents: { data: response.data ?? [], isLoading: false, error: null } });
    } catch (error: unknown) {
      const msg = extractErrorMessage(error);
      set((s) => ({ agents: { ...s.agents, isLoading: false, error: msg } }));
    }
  },

  fetchArtifacts: async () => {
    set((s) => ({ artifacts: { ...s.artifacts, isLoading: true, error: null } }));
    try {
      const response = await api.get('/artifacts');
      set({ artifacts: { data: response.data ?? [], isLoading: false, error: null } });
    } catch (error: unknown) {
      const msg = extractErrorMessage(error);
      set((s) => ({ artifacts: { ...s.artifacts, isLoading: false, error: msg } }));
    }
  },

  fetchMetrics: async (signal) => {
    if (signal?.aborted) return;
    if (inflightMetrics) return inflightMetrics;
    set({ metricsLoading: true });
    inflightMetrics = (async () => {
      try {
        const response = await api.get<MetricsData>('/metrics', { signal });
        set({
          metrics: response.data,
          metricsLoading: false,
          metricsError: null,
          metricsLastUpdated: new Date().toLocaleTimeString(),
        });
      } catch (error) {
        if (!signal?.aborted) {
          set({ metricsLoading: false, metricsError: extractErrorMessage(error) });
        } else {
          set({ metricsLoading: false });
        }
      } finally {
        inflightMetrics = null;
      }
    })();
    return inflightMetrics;
  },

  createWorkflow: async (workflow) => {
    set((s) => ({ workflows: { ...s.workflows, isLoading: true, error: null } }));
    try {
      const response = await api.post('/workflows', workflow);
      // Refresh list after creation
      get().fetchWorkflows();
      toast.success(`Workflow created successfully!`);
      return response.data as Workflow;
    } catch (error: unknown) {
      const msg = extractErrorMessage(error);
      set((s) => ({ workflows: { ...s.workflows, isLoading: false, error: msg } }));
      return null;
    }
  },

  deleteWorkflow: async (id) => {
    try {
      await api.delete(`/workflows/${id}`);
      set((s) => ({
        workflows: {
          ...s.workflows,
          data: s.workflows.data.filter((w) => w.id !== id),
        },
      }));
      toast.success('Workflow deleted successfully.');
      return true;
    } catch (error: unknown) {
      const msg = extractErrorMessage(error);
      set((s) => ({ workflows: { ...s.workflows, error: msg } }));
      toast.error(`Delete failed: ${msg}`);
      return false;
    }
  },

  executeWorkflow: async (id) => {
    try {
      const { data } = await api.post<{ runId?: string; status?: string }>(`/workflows/${id}/execute`, {});
      const status = data?.status ?? 'QUEUED';
      toast.success(
        status === 'QUEUED' ? 'Workflow execution queued.' : 'Workflow execution started.',
        data?.runId ? { label: 'Open run', to: `/executions?run=${encodeURIComponent(data.runId)}` } : undefined,
      );
      return true;
    } catch (error: unknown) {
      const msg = extractErrorMessage(error);
      set((s) => ({ workflows: { ...s.workflows, error: msg } }));
      toast.error(`Execution failed: ${msg}`);
      return false;
    }
  },
}));

function extractErrorMessage(error: unknown): string {
  if (error && typeof error === 'object') {
    const err = error as Record<string, unknown>;
    // Axios error shape
    if (err.response && typeof err.response === 'object') {
      const resp = err.response as Record<string, unknown>;
      if (resp.data && typeof resp.data === 'object') {
        const data = resp.data as Record<string, unknown>;
        if (typeof data.error === 'string') return data.error;
      }
      if (typeof resp.data === 'string') return resp.data;
    }
    if (typeof err.message === 'string') return err.message;
  }
  return 'An unknown error occurred';
}
