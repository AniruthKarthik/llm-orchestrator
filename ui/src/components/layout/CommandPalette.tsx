import { useEffect, useMemo, useRef, useState } from 'react';
import { useNavigate } from 'react-router-dom';
import * as Dialog from '@radix-ui/react-dialog';
import {
  Search,
  LayoutDashboard,
  GitBranch,
  GitFork,
  Package,
  Activity,
  ListTodo,
  Users,
  HardDrive,
  Database,
  Settings,
  Plus,
  Sun,
  Moon,
  HelpCircle,
  Sliders,
  Link2,
  CalendarClock,
  Webhook,
  BookOpen,
  PhoneCall,
  Server,
  Download,
  UserPlus,
  Wrench,
  CornerDownLeft,
  Copy,
  History,
} from 'lucide-react';
import { useTheme } from '@/hooks/useTheme';
import { useWorkflowStore } from '@/store/useWorkflowStore';
import { useDirtyGuard } from '@/context/DirtyGuardContext';
import { useSession } from '@/context/SessionContext';
import { getCapabilities } from '@/lib/permissions';
import api from '@/api/client';
import { toast } from '@/store/useToastStore';
import { ENV_VARS, HELP_TOPICS, rankSearchItems, type SearchableItem } from '@/lib/searchCatalog';
import type { Workflow } from '@/types';
import { cn } from '@/lib/utils';

type Category = 'All' | SearchableItem['group'];
const CATEGORIES: Category[] = ['All', 'Actions', 'Pages', 'Live', 'Config & ENV', 'Help'];
const RECENTS_KEY = 'orch:search-recents';

function loadRecents(): string[] {
  try {
    const parsed: unknown = JSON.parse(window.localStorage.getItem(RECENTS_KEY) ?? '[]');
    return Array.isArray(parsed) ? parsed.filter((x): x is string => typeof x === 'string').slice(0, 5) : [];
  } catch {
    return [];
  }
}

function saveRecent(id: string): string[] {
  const next = [id, ...loadRecents().filter((r) => r !== id)].slice(0, 5);
  try {
    window.localStorage.setItem(RECENTS_KEY, JSON.stringify(next));
  } catch {
    // ignore storage errors
  }
  return next;
}

interface CommandItem extends SearchableItem {
  icon: React.ReactNode;
  action: () => void;
}

export function CommandPalette({
  open,
  onClose,
  onOpenHelp,
}: {
  open: boolean;
  onClose: () => void;
  onOpenHelp: (topicId?: string) => void;
}) {
  const navigate = useNavigate();
  const { theme, toggleTheme } = useTheme();
  const { confirmLeave } = useDirtyGuard();
  const { role } = useSession();
  const caps = getCapabilities(role);
  const canAuthor = !role || caps.canAuthor;
  const isOwner = !role || caps.isOwner;

  const { workflows, agents, providers, fetchWorkflows, fetchAgents, fetchProviders } = useWorkflowStore();
  const [query, setQuery] = useState('');
  const [category, setCategory] = useState<Category>('All');
  const [activeIndex, setActiveIndex] = useState(0);
  const [recentIds, setRecentIds] = useState<string[]>(loadRecents);
  const [remoteWorkflows, setRemoteWorkflows] = useState<Workflow[]>([]);
  const [remoteLoading, setRemoteLoading] = useState(false);
  const [remoteError, setRemoteError] = useState<string | null>(null);
  const inputRef = useRef<HTMLInputElement>(null);
  const listRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    if (!open) return;
    queueMicrotask(() => {
      setQuery('');
      setCategory('All');
      setActiveIndex(0);
      setRecentIds(loadRecents());
      setRemoteWorkflows([]);
      setRemoteError(null);
      inputRef.current?.focus();
    });
    void fetchWorkflows();
    void fetchAgents();
    void fetchProviders();
  }, [open, fetchWorkflows, fetchAgents, fetchProviders]);

  // Debounced, cancellable server-side workflow search (UI-19)
  useEffect(() => {
    if (!open) return;
    const trimmed = query.trim();
    if (trimmed.length < 2) {
      queueMicrotask(() => {
        setRemoteWorkflows([]);
        setRemoteLoading(false);
        setRemoteError(null);
      });
      return;
    }
    const controller = new AbortController();
    const timer = setTimeout(async () => {
      setRemoteLoading(true);
      setRemoteError(null);
      try {
        const clauses = trimmed.split(',').map((c) => c.trim()).filter((c) => c.length >= 2);
        const searchTerm = clauses[0] ?? trimmed;
        const { data } = await api.get<{ items: Workflow[] }>('/workflows', {
          params: { search: searchTerm, limit: 25 },
          signal: controller.signal,
        });
        if (!controller.signal.aborted) {
          setRemoteWorkflows(Array.isArray(data?.items) ? data.items : []);
          setRemoteLoading(false);
        }
      } catch (err) {
        if (!controller.signal.aborted) {
          setRemoteLoading(false);
          setRemoteError(err instanceof Error ? err.message : 'Workspace search unavailable');
        }
      }
    }, 180);
    return () => {
      clearTimeout(timer);
      controller.abort();
    };
  }, [open, query]);

  const items = useMemo<CommandItem[]>(() => {
    const go = (to: string) => {
      onClose();
      confirmLeave(() => navigate(to));
    };
    const openHelp = (topicId?: string) => {
      onClose();
      onOpenHelp(topicId);
    };
    const copyEnv = async (name: string) => {
      try {
        await navigator.clipboard.writeText(name);
        toast.success(`Copied ${name} to clipboard`);
      } catch {
        toast.info(name);
      }
      onClose();
      onOpenHelp('env');
    };

    const actions: CommandItem[] = [
      ...(canAuthor ? [
        {
          id: 'act-new-wf',
          label: 'Create new workflow',
          description: 'Open the DAG builder canvas to draft a multi-step pipeline',
          group: 'Actions' as const,
          keywords: ['new', 'create', 'workflow', 'dag', 'builder', 'pipeline', 'add'],
          icon: <Plus size={14} />,
          action: () => go('/workflows/new'),
        },
        {
          id: 'act-add-agent',
          label: 'Add an agent',
          description: 'Open the Agent Registry create form to configure & publish a new specialist',
          group: 'Actions' as const,
          keywords: ['add', 'new', 'create', 'agent', 'specialist', 'configure', 'publish', 'llm'],
          icon: <UserPlus size={14} />,
          action: () => go('/agents?new=1'),
        },
        {
          id: 'act-cfg-agent',
          label: 'Configure agents & tools',
          description: 'Edit existing agents, assign providers, models, prompts, and capabilities',
          group: 'Actions' as const,
          keywords: ['configure', 'config', 'edit', 'agent', 'tools', 'prompt', 'role', 'model', 'settings'],
          icon: <Wrench size={14} />,
          action: () => go('/agents'),
        },
      ] : []),
      ...(isOwner ? [{
        id: 'act-members',
        label: 'Manage members & RBAC',
        description: 'Issue API keys, assign roles, and configure SSO access',
        group: 'Actions' as const,
        keywords: ['members', 'rbac', 'roles', 'api key', 'users', 'permissions', 'sso', 'settings', 'config'],
        icon: <Users size={14} />,
        action: () => go('/config#settings-members'),
      }] : []),
      {
        id: 'act-connectors',
        label: 'Connected accounts & OAuth',
        description: 'Register, refresh, or revoke delegated OAuth connector grants',
        group: 'Actions',
        keywords: ['oauth', 'connector', 'account', 'google', 'slack', 'consent', 'token', 'config', 'settings'],
        icon: <Link2 size={14} />,
        action: () => go('/config#settings-connectors'),
      },
      {
        id: 'act-schedules',
        label: 'Configure schedules',
        description: 'Set up cron and polling workflow runs',
        group: 'Actions',
        keywords: ['schedule', 'cron', 'timer', 'polling', 'automation', 'config', 'settings'],
        icon: <CalendarClock size={14} />,
        action: () => go('/config#settings-schedules'),
      },
      {
        id: 'act-triggers',
        label: 'Configure event triggers',
        description: 'Manage signed webhooks and automated event triggers',
        group: 'Actions',
        keywords: ['trigger', 'webhook', 'event', 'automation', 'ci', 'config', 'settings'],
        icon: <Webhook size={14} />,
        action: () => go('/config#settings-triggers'),
      },
      {
        id: 'act-knowledge',
        label: 'Manage knowledge corpus',
        description: 'Upload and scope documents for retrieval grounding',
        group: 'Actions',
        keywords: ['knowledge', 'rag', 'corpus', 'documents', 'retrieval', 'config', 'settings'],
        icon: <BookOpen size={14} />,
        action: () => go('/config#settings-knowledge'),
      },
      {
        id: 'act-voice',
        label: 'Voice sessions & handoff',
        description: 'Review consent-gated telephony sessions and escalation handoffs',
        group: 'Actions',
        keywords: ['voice', 'telephony', 'audio', 'call', 'handoff', 'consent', 'config', 'settings'],
        icon: <PhoneCall size={14} />,
        action: () => go('/config#settings-voice'),
      },
      {
        id: 'act-infra',
        label: 'Infrastructure & Compose YAML',
        description: 'View or edit docker-compose.yaml (when Compose editing is enabled)',
        group: 'Actions',
        keywords: ['compose', 'docker', 'yaml', 'infrastructure', 'config', 'settings', 'env'],
        icon: <Server size={14} />,
        action: () => go('/config#settings-infrastructure'),
      },
      {
        id: 'act-help',
        label: 'Open Help & Reference Guide',
        description: 'Guides, DAG edge instructions, ENV variables, and keyboard shortcuts',
        group: 'Actions',
        keywords: ['help', 'docs', 'guide', 'reference', 'manual', 'support', 'shortcuts', '?'],
        icon: <HelpCircle size={14} />,
        action: () => openHelp('overview'),
      },
      {
        id: 'act-theme',
        label: theme === 'light' ? 'Switch to dark theme' : 'Switch to light theme',
        description: 'Toggle between warm paper (light) and midnight slate (dark)',
        group: 'Actions',
        keywords: ['theme', 'dark', 'light', 'mode', 'appearance', 'color'],
        icon: theme === 'light' ? <Moon size={14} /> : <Sun size={14} />,
        action: () => { toggleTheme(); onClose(); },
      },
      {
        id: 'act-export-json',
        label: 'Export metrics (JSON)',
        description: 'Open /api/v1/metrics/export in a new tab',
        group: 'Actions',
        keywords: ['export', 'metrics', 'json', 'download', 'analytics', 'usage'],
        icon: <Download size={14} />,
        action: () => { window.open('/api/v1/metrics/export', '_blank', 'noreferrer'); onClose(); },
      },
      {
        id: 'act-export-prom',
        label: 'Export metrics (Prometheus)',
        description: 'Open Prometheus scrape output in a new tab',
        group: 'Actions',
        keywords: ['export', 'metrics', 'prometheus', 'prom', 'scrape', 'observability'],
        icon: <Download size={14} />,
        action: () => { window.open('/api/v1/metrics/export?format=prometheus', '_blank', 'noreferrer'); onClose(); },
      },
    ];

    const pages: CommandItem[] = [
      { id: 'pg-dash', label: 'Dashboard', description: 'Workspace overview, KPI ledger, budgets & alerts', group: 'Pages', keywords: ['home', 'overview', 'metrics', 'stats'], icon: <LayoutDashboard size={14} />, action: () => go('/') },
      { id: 'pg-wf', label: 'Workflows', description: 'Browse, filter, run, and inspect DAG definitions', group: 'Pages', keywords: ['dag', 'pipelines', 'library'], icon: <GitBranch size={14} />, action: () => go('/workflows') },
      { id: 'pg-tpl', label: 'Templates & Apps', description: 'Reusable blueprints and published end-user apps', group: 'Pages', keywords: ['template', 'publish', 'app', 'blueprint'], icon: <Package size={14} />, action: () => go('/templates') },
      { id: 'pg-exec', label: 'Executions', description: 'Pending approvals, uncertain actions, run history & live trace', group: 'Pages', keywords: ['runs', 'approvals', 'trace', 'logs', 'monitor'], icon: <Activity size={14} />, action: () => go('/executions') },
      { id: 'pg-q', label: 'Queues & Tasks', description: 'Live pending, running, and approval-gated tasks', group: 'Pages', keywords: ['queue', 'tasks', 'jobs', 'scheduler'], icon: <ListTodo size={14} />, action: () => go('/queues') },
      { id: 'pg-ag', label: 'Agents', description: 'Create, configure, and publish specialist agents', group: 'Pages', keywords: ['agent', 'registry', 'catalog', 'add', 'configure'], icon: <Users size={14} />, action: () => go('/agents') },
      { id: 'pg-gl', label: 'Goals', description: 'Submit goals and inspect hierarchical delegation traces', group: 'Pages', keywords: ['goal', 'planner', 'delegation', 'handoff'], icon: <GitFork size={14} />, action: () => go('/goals') },
      { id: 'pg-prov', label: 'Providers', description: 'Configured LLM adapters, model catalogs & routing policies', group: 'Pages', keywords: ['provider', 'openai', 'anthropic', 'gemini', 'groq', 'models', 'configure'], icon: <HardDrive size={14} />, action: () => go('/providers') },
      { id: 'pg-art', label: 'Artifacts & Memory', description: 'Run outputs, uploaded files, and workspace memory', group: 'Pages', keywords: ['artifact', 'file', 'memory', 'storage', 'download'], icon: <Database size={14} />, action: () => go('/artifacts') },
      { id: 'pg-cfg', label: 'Settings', description: 'Members, OAuth connectors, schedules, triggers, knowledge & voice', group: 'Pages', keywords: ['config', 'configuration', 'settings', 'env', 'admin'], icon: <Settings size={14} />, action: () => go('/config') },
    ];

    const mergedWorkflows = new Map<string, Workflow>();
    for (const wf of workflows.data) mergedWorkflows.set(wf.id, wf);
    for (const wf of remoteWorkflows) mergedWorkflows.set(wf.id, wf);

    const liveItems: CommandItem[] = [
      ...Array.from(mergedWorkflows.values()).map((wf): CommandItem => ({
        id: `live-wf-${wf.id}`,
        label: wf.name,
        description: wf.description || `Workflow · ${wf.id}`,
        badge: wf.status || 'Workflow',
        group: 'Live',
        keywords: ['workflow', 'dag', wf.id, wf.status ?? ''],
        icon: <GitBranch size={14} />,
        action: () => go(`/workflows/${encodeURIComponent(wf.id)}`),
      })),
      ...agents.data.slice(0, 15).map((ag): CommandItem => ({
        id: `live-ag-${ag.id}`,
        label: ag.name || ag.id,
        description: `${ag.role}${ag.provider ? ` · ${ag.provider}` : ''}${ag.model ? ` / ${ag.model}` : ''}`,
        badge: 'Agent',
        group: 'Live',
        keywords: ['agent', ag.id, ag.role, ag.provider ?? '', ag.model ?? ''],
        icon: <Users size={14} />,
        action: () => go('/agents'),
      })),
      ...providers.data.map((p): CommandItem => ({
        id: `live-prov-${p.name}`,
        label: p.name,
        description: `${p.models.length} discovered model${p.models.length === 1 ? '' : 's'}`,
        badge: 'Provider',
        group: 'Live',
        keywords: ['provider', 'model', 'llm', ...p.models.slice(0, 10)],
        icon: <HardDrive size={14} />,
        action: () => go('/providers'),
      })),
    ];

    const envItems: CommandItem[] = ENV_VARS.map((v) => ({
      id: `env-${v.name}`,
      label: v.name,
      description: v.description,
      badge: v.section,
      group: 'Config & ENV',
      keywords: [...v.keywords, 'configuration', 'config', 'env', v.section.toLowerCase(), v.defaultValue ?? ''],
      icon: <Sliders size={14} />,
      action: () => void copyEnv(v.name),
    }));

    const helpItems: CommandItem[] = HELP_TOPICS.map((t) => ({
      id: `help-${t.id}`,
      label: t.title,
      description: t.summary,
      badge: 'Guide',
      group: 'Help',
      keywords: ['help', 'guide', 'docs', ...t.keywords],
      icon: <HelpCircle size={14} />,
      action: () => openHelp(t.id),
    }));

    return [...actions, ...pages, ...liveItems, ...envItems, ...helpItems];
  }, [navigate, onClose, onOpenHelp, theme, toggleTheme, workflows.data, remoteWorkflows, agents.data, providers.data, canAuthor, isOwner, confirmLeave]);

  const rankedAll = useMemo(() => rankSearchItems(items, query), [items, query]);

  const counts = useMemo(() => {
    const map: Record<Category, number> = {
      All: rankedAll.length,
      Actions: 0,
      Pages: 0,
      Live: 0,
      'Config & ENV': 0,
      Help: 0,
    };
    for (const item of rankedAll) map[item.group] += 1;
    return map;
  }, [rankedAll]);

  const visible = useMemo(() => {
    const filtered = category === 'All' ? rankedAll : rankedAll.filter((i) => i.group === category);
    return query.trim() ? filtered.slice(0, 40) : filtered.slice(0, 28);
  }, [rankedAll, category, query]);

  const recentItems = useMemo(() => {
    if (query.trim() || category !== 'All') return [];
    const byId = new Map(items.map((item) => [item.id, item]));
    return recentIds.map((rid) => byId.get(rid)).filter((item): item is CommandItem => Boolean(item));
  }, [items, recentIds, query, category]);

  const runItem = (item: CommandItem) => {
    setRecentIds(saveRecent(item.id));
    item.action();
  };

  const clampedIndex = Math.min(activeIndex, Math.max(0, visible.length - 1));

  useEffect(() => {
    if (!open) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'ArrowDown') {
        e.preventDefault();
        setActiveIndex((idx) => (visible.length === 0 ? 0 : (idx + 1) % visible.length));
      } else if (e.key === 'ArrowUp') {
        e.preventDefault();
        setActiveIndex((idx) => (visible.length === 0 ? 0 : (idx - 1 + visible.length) % visible.length));
      } else if (e.key === 'Enter' && visible[clampedIndex]) {
        e.preventDefault();
        setRecentIds(saveRecent(visible[clampedIndex].id));
        visible[clampedIndex].action();
      } else if (e.key === 'Tab') {
        e.preventDefault();
        const curIdx = CATEGORIES.indexOf(category);
        const nextIdx = e.shiftKey
          ? (curIdx - 1 + CATEGORIES.length) % CATEGORIES.length
          : (curIdx + 1) % CATEGORIES.length;
        setCategory(CATEGORIES[nextIdx]);
        setActiveIndex(0);
      }
    };
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, [open, visible, clampedIndex, category]);

  useEffect(() => {
    const activeEl = listRef.current?.querySelector(`[data-idx="${clampedIndex}"]`);
    activeEl?.scrollIntoView({ block: 'nearest' });
  }, [clampedIndex]);

  const groupedVisible = new Map<SearchableItem['group'], Array<{ item: CommandItem; flatIdx: number }>>();
  visible.forEach((item, flatIdx) => {
    const arr = groupedVisible.get(item.group) ?? [];
    arr.push({ item, flatIdx });
    groupedVisible.set(item.group, arr);
  });

  const groupBadgeStyle = (group: SearchableItem['group']) => {
    if (group === 'Actions') return 'bg-accent text-accent-foreground border-primary/25';
    if (group === 'Config & ENV') return 'bg-gold-soft text-warning-text border-gold-border';
    if (group === 'Help') return 'bg-info-bg text-info-text border-info-border';
    if (group === 'Live') return 'bg-success-bg text-success-text border-success-border';
    return 'bg-secondary text-muted-foreground border-border';
  };

  return (
    <Dialog.Root open={open} onOpenChange={(next) => { if (!next) onClose(); }}>
      <Dialog.Portal>
        <Dialog.Overlay className="fixed inset-0 z-[100] bg-black/45 backdrop-blur-[2px]" />
        <Dialog.Content
          aria-label="Global search"
          aria-describedby={undefined}
          onOpenAutoFocus={(e) => {
            e.preventDefault();
            inputRef.current?.focus();
          }}
          onCloseAutoFocus={(e) => e.preventDefault()}
          className="fixed left-1/2 top-[10vh] z-[101] -translate-x-1/2 w-[calc(100%-2rem)] max-w-2xl rounded-md border border-border-strong bg-popover shadow-[var(--shadow-elevated)] overflow-hidden flex flex-col max-h-[76vh] animate-rise focus:outline-none"
        >
          <Dialog.Title className="sr-only">Global search</Dialog.Title>
          <div className="h-[3px] w-full bg-gradient-to-r from-primary via-gold to-primary shrink-0" />

        {/* Search Input */}
        <div className="flex items-center gap-3 px-4 py-3.5 border-b border-border bg-card shrink-0">
          <Search size={16} className="text-primary shrink-0" />
          <input
            ref={inputRef}
            autoFocus
            value={query}
            onChange={(e) => { setQuery(e.target.value); setActiveIndex(0); }}
            placeholder='Search anything — "add agent", "ENV", "delete edge", or "agent, env"…'
            className="flex-1 bg-transparent text-sm text-foreground placeholder:text-muted-foreground focus:outline-none"
          />
          {query && (
            <button
              type="button"
              onClick={() => { setQuery(''); setActiveIndex(0); inputRef.current?.focus(); }}
              className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground hover:text-foreground px-1.5 py-0.5 rounded-sm border border-border bg-background"
            >
              Clear
            </button>
          )}
          <kbd className="font-mono text-[10px] px-1.5 py-0.5 rounded-sm border border-border bg-secondary text-muted-foreground shrink-0">
            ESC
          </kbd>
        </div>

        {/* Category Filter Tabs */}
        <div className="px-4 py-2 border-b border-border bg-secondary/40 flex items-center gap-1.5 overflow-x-auto shrink-0">
          {CATEGORIES.map((cat) => {
            const active = category === cat;
            return (
              <button
                key={cat}
                type="button"
                onClick={() => { setCategory(cat); setActiveIndex(0); }}
                className={cn(
                  'inline-flex items-center gap-1.5 px-2.5 py-1 rounded-sm font-mono text-[10px] uppercase tracking-[0.06em] border whitespace-nowrap transition-all',
                  active
                    ? 'bg-primary text-primary-foreground border-primary shadow-2xs'
                    : 'bg-card border-border text-muted-foreground hover:text-foreground hover:bg-secondary'
                )}
              >
                <span>{cat}</span>
                <span className={cn('tabular-nums text-[10px]', active ? 'text-primary-foreground' : 'text-muted-foreground')}>
                  {counts[cat]}
                </span>
              </button>
            );
          })}
        </div>

        {/* Grouped Multi-Item Results */}
        <div ref={listRef} className="flex-1 overflow-y-auto py-2">
          {(remoteLoading || remoteError) && (
            <div className="px-4 py-1.5 text-[11px] flex items-center justify-between gap-2 border-b border-border/60 mb-1">
              {remoteLoading && <span className="text-muted-foreground" role="status">Searching workspace workflows…</span>}
              {remoteError && !remoteLoading && <span className="text-warning-text" role="alert">Workspace search unavailable: {remoteError}</span>}
            </div>
          )}
          {recentItems.length > 0 && (
            <div className="mb-2 border-b border-border/70 pb-2">
              <div className="px-4 py-1.5 flex items-center justify-between font-mono text-[10px] uppercase tracking-[0.14em] text-muted-foreground font-semibold">
                <span className="inline-flex items-center gap-1.5">
                  <History size={11} className="text-gold" />
                  Recent
                </span>
                <span className="tabular-nums text-muted-foreground">{recentItems.length}</span>
              </div>
              {recentItems.map((item) => (
                <button
                  key={`recent-${item.id}`}
                  type="button"
                  onClick={() => runItem(item)}
                  className="w-full px-4 py-2 flex items-center justify-between gap-3 text-left text-xs text-foreground hover:bg-secondary/60 transition-colors"
                >
                  <span className="flex items-center gap-2.5 min-w-0">
                    <span className="text-muted-foreground shrink-0">{item.icon}</span>
                    <span className="truncate font-medium">{item.label}</span>
                  </span>
                  <span className="font-mono text-[9px] uppercase tracking-wider text-muted-foreground shrink-0">
                    {item.group}
                  </span>
                </button>
              ))}
            </div>
          )}
          {visible.length === 0 ? (
            <div className="px-6 py-10 text-center space-y-2">
              <p className="font-display text-lg text-foreground">No matches found</p>
              <p className="text-xs text-muted-foreground">
                Try searching <span className="font-mono">agent</span>, <span className="font-mono">env</span>, <span className="font-mono">database</span>, <span className="font-mono">help</span>, or combine queries with a comma like <span className="font-mono">agent, env</span>.
              </p>
            </div>
          ) : (
            Array.from(groupedVisible.entries()).map(([group, entries]) => (
              <div key={group} className="mb-2 last:mb-0">
                <div className="px-4 py-1.5 flex items-center justify-between font-mono text-[10px] uppercase tracking-[0.14em] text-muted-foreground font-semibold">
                  <span className="inline-flex items-center gap-1.5">
                    <span className="w-2 h-px bg-gold inline-block" aria-hidden="true" />
                    {group}
                  </span>
                  <span className="tabular-nums text-muted-foreground">{entries.length}</span>
                </div>
                {entries.map(({ item, flatIdx }) => {
                  const isActive = flatIdx === clampedIndex;
                  return (
                    <button
                      key={item.id}
                      data-idx={flatIdx}
                      type="button"
                      onMouseEnter={() => setActiveIndex(flatIdx)}
                      onClick={() => runItem(item)}
                      className={cn(
                        'w-full px-4 py-2.5 flex items-center justify-between gap-3 text-left transition-colors border-l-[3px]',
                        isActive
                          ? 'bg-accent/85 border-l-primary text-foreground'
                          : 'border-l-transparent text-foreground hover:bg-secondary/60'
                      )}
                    >
                      <span className="flex items-start gap-3 min-w-0 flex-1">
                        <span
                          className={cn(
                            'mt-0.5 w-7 h-7 rounded-sm border flex items-center justify-center shrink-0',
                            isActive
                              ? 'bg-card border-primary/35 text-primary'
                              : 'bg-background border-border text-muted-foreground'
                          )}
                        >
                          {item.icon}
                        </span>
                        <span className="min-w-0 flex-1">
                          <span className={cn('block text-[13px] font-medium truncate', item.group === 'Config & ENV' && 'font-mono text-xs')}>
                            {item.label}
                          </span>
                          {item.description && (
                            <span className="block text-[11px] text-muted-foreground truncate mt-0.5">
                              {item.description}
                            </span>
                          )}
                        </span>
                      </span>
                      <span className="flex items-center gap-2 shrink-0">
                        {item.badge && (
                          <span className={cn('hidden sm:inline-flex font-mono text-[9px] uppercase tracking-wider px-1.5 py-0.5 rounded-sm border', groupBadgeStyle(item.group))}>
                            {item.badge}
                          </span>
                        )}
                        {item.group === 'Config & ENV' && isActive ? (
                          <Copy size={12} className="text-primary" />
                        ) : isActive ? (
                          <CornerDownLeft size={12} className="text-primary" />
                        ) : null}
                      </span>
                    </button>
                  );
                })}
              </div>
            ))
          )}
        </div>

        {/* Footer Hints */}
        <div className="px-4 py-2 border-t border-border bg-secondary/50 flex flex-wrap items-center justify-between gap-2 font-mono text-[9.5px] text-muted-foreground shrink-0">
          <div className="flex items-center gap-3">
            <span><kbd className="px-1 py-0.5 rounded-sm border border-border bg-card">↑↓</kbd> navigate</span>
            <span><kbd className="px-1 py-0.5 rounded-sm border border-border bg-card">↵</kbd> select</span>
            <span><kbd className="px-1 py-0.5 rounded-sm border border-border bg-card">tab</kbd> filter</span>
          </div>
          <span>Tip: separate multiple items with a comma (<span className="text-foreground">agent, env</span>)</span>
        </div>
        </Dialog.Content>
      </Dialog.Portal>
    </Dialog.Root>
  );
}
