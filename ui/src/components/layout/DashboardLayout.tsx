import React, { useState, useEffect, useRef } from 'react';
import { Link, useLocation, useNavigate } from 'react-router-dom';
import {
  LayoutDashboard,
  GitBranch,
  GitFork,
  Package,
  Settings,
  Activity,
  Database,
  Users,
  HardDrive,
  ListTodo,
  Sun,
  Moon,
  Coins,
  Plus,
  Search,
  Layers,
  HelpCircle,
  LogOut,
} from 'lucide-react';
import { cn } from '@/lib/utils';
import { useWebSocket } from '@/hooks/useWebSocket';
import { WsContext } from '@/context/WsContext';
import { useDirtyGuard } from '@/context/DirtyGuardContext';
import { useSession } from '@/context/SessionContext';
import { getCapabilities } from '@/lib/permissions';
import { useStorageMode } from '@/hooks/useStorageMode';
import { useTheme } from '@/hooks/useTheme';
import { InMemoryBanner } from '@/components/ui/InMemoryBanner';
import { CommandPalette } from '@/components/layout/CommandPalette';
import { HelpModal } from '@/components/layout/HelpModal';
import { toast } from '@/store/useToastStore';
import { useWorkflowStore } from '@/store/useWorkflowStore';

function useTokenUsage() {
  const usage = useWorkflowStore((state) => state.metrics?.tokenUsage);
  const fetchMetrics = useWorkflowStore((state) => state.fetchMetrics);

  useEffect(() => {
    const controller = new AbortController();
    let timer: ReturnType<typeof setTimeout>;
    async function refresh() {
      await fetchMetrics(controller.signal);
      if (!controller.signal.aborted) timer = setTimeout(refresh, 10_000);
    }
    void refresh();
    return () => {
      controller.abort();
      clearTimeout(timer);
    };
  }, [fetchMetrics]);

  return usage;
}

function fmt(n: number): string {
  if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(1)}M`;
  if (n >= 1_000) return `${(n / 1_000).toFixed(1)}k`;
  return String(n);
}

function TokenUsagePopover() {
  const usage = useTokenUsage();
  const [open, setOpen] = useState(false);
  const wrapRef = useRef<HTMLDivElement>(null);
  const btnRef = useRef<HTMLButtonElement>(null);

  useEffect(() => {
    if (!open) return;
    const onClick = (e: MouseEvent) => {
      if (wrapRef.current && !wrapRef.current.contains(e.target as Node)) setOpen(false);
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        setOpen(false);
        btnRef.current?.focus();
      }
    };
    window.addEventListener('mousedown', onClick);
    window.addEventListener('keydown', onKey);
    return () => {
      window.removeEventListener('mousedown', onClick);
      window.removeEventListener('keydown', onKey);
    };
  }, [open]);

  const total = usage?.totalTokens ?? 0;
  const prompt = usage?.totalPromptTokens ?? 0;
  const completion = usage?.totalCompletionTokens ?? 0;
  const byModel = usage?.byModel ?? [];

  return (
    <div ref={wrapRef} className="relative shrink-0">
      <button
        ref={btnRef}
        type="button"
        onClick={() => setOpen((o) => !o)}
        aria-expanded={open}
        aria-label={`Token Usage: ${total === 0 ? 'none recorded' : `${fmt(total)} tokens`}`}
        className="inline-flex items-center gap-1.5 h-8 px-2 sm:px-2.5 rounded-md border border-border bg-card hover:bg-secondary text-xs font-medium text-foreground transition-colors shrink-0"
      >
        <Coins size={13} className="text-warning-text shrink-0" />
        <span className="hidden md:inline text-muted-foreground">Token Usage</span>
        <span className="font-mono font-semibold tabular-nums">{total === 0 ? '—' : fmt(total)}</span>
      </button>

      {open && (
        <div
          role="dialog"
          aria-label="Token usage summary"
          className="absolute right-0 mt-2 w-64 max-w-[calc(100vw-2rem)] rounded-md border border-border-strong bg-popover shadow-xl p-3.5 text-xs space-y-2.5 z-50"
        >
          <div className="flex items-center justify-between border-b border-border pb-2">
            <span className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground font-semibold">
              Token Usage
            </span>
            <span className="font-mono font-semibold text-foreground tabular-nums">
              {total === 0 ? '0' : fmt(total)}
            </span>
          </div>
          {total === 0 ? (
            <p className="text-muted-foreground">No token usage recorded yet.</p>
          ) : (
            <div className="space-y-1.5">
              <div className="flex justify-between text-muted-foreground">
                <span>Prompt</span>
                <span className="font-mono font-medium text-foreground tabular-nums">{fmt(prompt)}</span>
              </div>
              <div className="flex justify-between text-muted-foreground">
                <span>Completion</span>
                <span className="font-mono font-medium text-foreground tabular-nums">{fmt(completion)}</span>
              </div>
              {byModel.length > 0 && (
                <div className="pt-2 border-t border-border space-y-1">
                  <div className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">By model</div>
                  {byModel.map((m) => (
                    <div key={m.model} className="flex justify-between items-center gap-2">
                      <span className="truncate font-mono text-[11px] text-muted-foreground" title={m.model}>
                        {m.model}
                      </span>
                      <span className="font-mono font-medium text-foreground tabular-nums shrink-0">{fmt(m.totalTokens)}</span>
                    </div>
                  ))}
                </div>
              )}
            </div>
          )}
          <p className="text-[10px] text-muted-foreground pt-1 border-t border-border">
            Totals from recorded executions
          </p>
        </div>
      )}
    </div>
  );
}

const navItems = [
  { icon: <LayoutDashboard size={13} />, label: 'Dashboard', to: '/' },
  { icon: <GitBranch size={13} />, label: 'Workflows', to: '/workflows' },
  { icon: <Package size={13} />, label: 'Templates', to: '/templates' },
  { icon: <Activity size={13} />, label: 'Executions', to: '/executions' },
  { icon: <ListTodo size={13} />, label: 'Queues & Tasks', to: '/queues' },
  { icon: <Users size={13} />, label: 'Agents', to: '/agents' },
  { icon: <GitFork size={13} />, label: 'Goals', to: '/goals' },
  { icon: <HardDrive size={13} />, label: 'Providers', to: '/providers' },
  { icon: <Database size={13} />, label: 'Artifacts & Memory', to: '/artifacts' },
  { icon: <Settings size={13} />, label: 'Settings', to: '/config' },
];

export const DashboardLayout = ({ children }: { children: React.ReactNode }) => {
  const location = useLocation();
  const navigate = useNavigate();
  const { confirmLeave } = useDirtyGuard();
  const { role, membersEnabled, signOut } = useSession();
  const caps = getCapabilities(role);
  const canAuthor = !role || caps.canAuthor;

  const { isConnected, events, addListener } = useWebSocket();
  const storageMode = useStorageMode();
  const { theme, toggleTheme } = useTheme();
  const [cmdOpen, setCmdOpen] = useState(false);
  const [helpOpen, setHelpOpen] = useState(false);
  const [helpTopic, setHelpTopic] = useState<string | undefined>(undefined);
  const lastTriggerRef = useRef<HTMLElement | null>(null);
  const desktopSearchBtnRef = useRef<HTMLButtonElement>(null);
  const mobileSearchBtnRef = useRef<HTMLButtonElement>(null);
  const helpBtnRef = useRef<HTMLButtonElement>(null);
  const navRef = useRef<HTMLElement>(null);

  const openCommandPalette = (trigger?: HTMLElement | null) => {
    lastTriggerRef.current = trigger ?? (document.activeElement as HTMLElement | null);
    setHelpOpen(false);
    setCmdOpen(true);
  };

  const closeCommandPalette = () => {
    setCmdOpen(false);
    const el = lastTriggerRef.current;
    lastTriggerRef.current = null;
    if (el && document.contains(el)) {
      requestAnimationFrame(() => el.focus());
    }
  };

  const openHelp = (topicId?: string, trigger?: HTMLElement | null) => {
    lastTriggerRef.current = trigger ?? (document.activeElement as HTMLElement | null);
    setHelpTopic(topicId);
    setHelpOpen(true);
  };

  const closeHelp = () => {
    setHelpOpen(false);
    const el = lastTriggerRef.current;
    lastTriggerRef.current = null;
    if (el && document.contains(el)) {
      requestAnimationFrame(() => el.focus());
    }
  };

  const guardedNavigate = (to: string, e?: React.MouseEvent) => {
    if (e && (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey || e.button !== 0)) return;
    if (to === location.pathname) return;
    e?.preventDefault();
    confirmLeave(() => navigate(to));
  };

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'k') {
        e.preventDefault();
        if (cmdOpen) {
          closeCommandPalette();
        } else {
          openCommandPalette(document.activeElement as HTMLElement | null);
        }
        return;
      }
      const tag = (e.target as HTMLElement | null)?.tagName;
      const isEditable = tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || (e.target as HTMLElement | null)?.isContentEditable;
      if (!isEditable && e.key === '?' && !e.metaKey && !e.ctrlKey && !e.altKey) {
        e.preventDefault();
        if (helpOpen) {
          closeHelp();
        } else {
          setCmdOpen(false);
          openHelp('overview', document.activeElement as HTMLElement | null);
        }
      }
    };
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, [cmdOpen, helpOpen]);

  // Scroll active nav link into view on horizontal mobile rail
  useEffect(() => {
    const activeLink = navRef.current?.querySelector('[aria-current="page"]');
    activeLink?.scrollIntoView({ behavior: 'auto', block: 'nearest', inline: 'nearest' });
  }, [location.pathname]);

  React.useEffect(() => {
    return addListener((e) => {
      switch (e.type) {
        case 'WORKFLOW_STARTED':
          toast.info('Workflow execution started', e.runId ? { label: 'Open run', to: `/executions?run=${encodeURIComponent(e.runId)}` } : undefined);
          break;
        case 'WORKFLOW_COMPLETED':
          toast.success('Workflow completed successfully', e.runId ? { label: 'View trace', to: `/executions?run=${encodeURIComponent(e.runId)}` } : undefined);
          break;
        case 'WORKFLOW_FAILED': {
          const error = e.payload?.error;
          toast.error(
            `Workflow failed: ${typeof error === 'string' ? error : 'Unknown error'}`,
            e.runId ? { label: 'Inspect run', to: `/executions?run=${encodeURIComponent(e.runId)}` } : { label: 'Executions', to: '/executions' },
          );
          break;
        }
        case 'TASK_FAILED': {
          const error = e.payload?.error;
          toast.error(
            `Task ${e.taskId} failed: ${typeof error === 'string' ? error : 'Unknown error'}`,
            e.runId ? { label: 'Inspect run', to: `/executions?run=${encodeURIComponent(e.runId)}` } : { label: 'Executions', to: '/executions' },
          );
          break;
        }
        case 'TASK_WAITING_FOR_APPROVAL':
          toast.warning(
            `Task ${e.taskId} requires manual approval`,
            { label: 'Review approval', to: e.runId ? `/executions?run=${encodeURIComponent(e.runId)}` : '/executions' },
          );
          break;
      }
    });
  }, [addListener]);

  const isRouteActive = (to: string) =>
    location.pathname === to || (to !== '/' && location.pathname.startsWith(to));

  return (
    <div className="min-h-screen h-screen flex flex-col bg-background overflow-hidden text-sm">
      <a
        href="#main-content"
        className="sr-only focus:not-sr-only focus:fixed focus:top-2 focus:left-2 focus:z-[200] focus:rounded-md focus:bg-primary focus:px-3 focus:py-2 focus:text-xs focus:font-medium focus:text-primary-foreground focus:shadow-lg"
      >
        Skip to main content
      </a>

      <CommandPalette open={cmdOpen} onClose={closeCommandPalette} onOpenHelp={(topicId) => openHelp(topicId, helpBtnRef.current)} />
      <HelpModal open={helpOpen} initialTopicId={helpTopic} onClose={closeHelp} />

      {/* Dual-tier top masthead */}
      <header
        className="bg-card/95 backdrop-blur-md shrink-0 z-30 relative"
        style={{ boxShadow: 'var(--shadow-masthead)' }}
      >
        <span
          aria-hidden="true"
          className="absolute inset-x-0 top-0 h-[2px] bg-gradient-to-r from-primary via-gold to-primary opacity-80"
        />
        {/* Tier 1: Brand + Command Search + Actions */}
        <div className="h-14 px-3 sm:px-6 flex items-center justify-between gap-2 sm:gap-4 border-b border-border/75">
          <div className="flex items-center gap-2 sm:gap-3 min-w-0 shrink">
            <Link
              to="/"
              onClick={(e) => guardedNavigate('/', e)}
              aria-label="LLM Orchestrator home"
              className="flex items-center gap-2 group min-w-0 shrink"
            >
              <div className="w-8 h-8 rounded-sm bg-gradient-to-br from-primary to-primary-hover text-primary-foreground flex items-center justify-center shadow-[var(--shadow-primary)] ring-1 ring-white/15 group-hover:scale-[1.03] transition-transform shrink-0">
                <Layers size={15} />
              </div>
              <span className="hidden min-[400px]:inline sm:hidden font-display text-[15px] font-semibold tracking-tight text-foreground truncate">
                Orchestrator
              </span>
              <span className="hidden sm:inline font-display text-[17px] font-semibold tracking-tight text-foreground whitespace-nowrap">
                LLM Orchestrator
              </span>
            </Link>
            <span className="hidden md:inline-block h-5 w-px bg-border shrink-0" aria-hidden="true" />
            <span
              title={isConnected ? 'Real-time event stream connected' : 'Real-time event stream disconnected'}
              className={cn(
                'hidden sm:inline-flex items-center gap-1.5 font-mono text-[10px] font-medium uppercase tracking-[0.1em] px-2.5 py-0.5 rounded-sm border shadow-[inset_0_1px_0_rgba(255,255,255,0.3)] shrink-0',
                isConnected
                  ? 'bg-success-bg border-success-border text-success-text'
                  : 'bg-danger-bg border-danger-border text-danger-text',
              )}
            >
              <span
                className={cn(
                  'w-1.5 h-1.5 rounded-full',
                  isConnected ? 'bg-success-text animate-pulse' : 'bg-danger-text',
                )}
              />
              {isConnected ? 'Live' : 'Offline'}
            </span>
          </div>

          {/* Center Global Search trigger */}
          <button
            ref={desktopSearchBtnRef}
            type="button"
            onClick={() => openCommandPalette(desktopSearchBtnRef.current)}
            className="hidden lg:flex items-center justify-between gap-4 h-8 w-80 xl:w-[400px] px-3 rounded-md border border-input bg-background/80 hover:bg-card hover:border-border-strong text-xs text-muted-foreground transition-all shadow-[inset_0_1px_2px_rgba(25,23,20,0.04)]"
          >
            <span className="inline-flex items-center gap-2 truncate">
              <Search size={13} className="text-primary/80 shrink-0" />
              <span className="truncate">Search pages, workflows, ENV, help…</span>
            </span>
            <kbd className="font-mono text-[10px] px-1.5 py-0.5 rounded-sm border border-border-strong/70 bg-card text-muted-foreground shadow-2xs shrink-0">
              ⌘K
            </kbd>
          </button>

          {/* Right Utilities */}
          <div className="flex items-center gap-1.5 sm:gap-2 shrink-0">
            <button
              ref={mobileSearchBtnRef}
              type="button"
              onClick={() => openCommandPalette(mobileSearchBtnRef.current)}
              aria-label="Open global search"
              className="lg:hidden inline-flex items-center justify-center h-8 w-8 rounded-md border border-border bg-card text-muted-foreground hover:text-foreground hover:bg-secondary transition-colors shrink-0"
            >
              <Search size={14} />
            </button>

            <TokenUsagePopover />

            <button
              ref={helpBtnRef}
              type="button"
              onClick={() => openHelp('overview', helpBtnRef.current)}
              aria-label="Open help guide"
              title="Help & ENV reference (?)"
              className="inline-flex items-center justify-center gap-1.5 h-8 w-8 md:w-auto md:px-2.5 rounded-md text-xs font-medium text-muted-foreground hover:text-foreground hover:bg-secondary transition-all border border-border bg-card shadow-[var(--shadow-card)] shrink-0"
            >
              <HelpCircle size={13} className="text-primary shrink-0" />
              <span className="hidden md:inline">Help</span>
            </button>

            <button
              type="button"
              onClick={toggleTheme}
              aria-label={theme === 'light' ? 'Switch to dark mode' : 'Switch to light mode'}
              title={theme === 'light' ? 'Switch to dark mode' : 'Switch to light mode'}
              className="inline-flex items-center justify-center gap-1.5 h-8 w-8 md:w-auto md:px-2.5 rounded-md text-xs font-medium text-muted-foreground hover:text-foreground hover:bg-secondary transition-all border border-border bg-card shadow-[var(--shadow-card)] shrink-0"
            >
              {theme === 'light' ? <Moon size={13} className="text-gold shrink-0" /> : <Sun size={13} className="text-gold shrink-0" />}
              <span className="hidden md:inline">{theme === 'light' ? 'Dark' : 'Light'}</span>
            </button>

            {membersEnabled && (
              <button
                type="button"
                onClick={() => confirmLeave(() => { void signOut(); })}
                aria-label="Sign out"
                title="Sign out"
                className="inline-flex items-center justify-center gap-1.5 h-8 w-8 md:w-auto md:px-2.5 rounded-md text-xs font-medium text-muted-foreground hover:text-danger-text hover:bg-danger-bg hover:border-danger-border transition-all border border-border bg-card shadow-[var(--shadow-card)] shrink-0"
              >
                <LogOut size={13} className="shrink-0" />
                <span className="hidden xl:inline">Sign out</span>
              </button>
            )}

            {canAuthor && !['/', '/workflows', '/workflows/new'].includes(location.pathname) && (
              <Link
                to="/workflows/new"
                onClick={(e) => guardedNavigate('/workflows/new', e)}
                aria-label="New workflow"
                className="btn-primary inline-flex items-center justify-center gap-1.5 h-8 w-8 sm:w-auto sm:px-3.5 rounded-md bg-primary text-primary-foreground text-xs font-medium hover:bg-primary-hover transition-all shrink-0"
              >
                <Plus size={13} className="shrink-0" />
                <span className="hidden sm:inline">New workflow</span>
              </Link>
            )}
          </div>
        </div>

        {/* Tier 2: Horizontal Underline Navigation Rail with mobile scroll-fade hints */}
        <div className="relative bg-sidebar/85">
          <nav
            ref={navRef}
            aria-label="Primary navigation"
            className="px-3 sm:px-6 flex items-center gap-1 overflow-x-auto h-10"
          >
            {navItems.map((item) => {
              const active = isRouteActive(item.to);
              return (
                <Link
                  key={item.to}
                  to={item.to}
                  onClick={(e) => guardedNavigate(item.to, e)}
                  aria-current={active ? 'page' : undefined}
                  className={cn(
                    'relative h-full inline-flex items-center gap-1.5 px-2.5 sm:px-3 text-[12px] font-medium whitespace-nowrap transition-all shrink-0',
                    active
                      ? 'text-foreground bg-primary-soft/55'
                      : 'text-muted-foreground hover:text-foreground hover:bg-secondary/50',
                  )}
                >
                  <span className={cn('transition-colors', active ? 'text-primary' : 'text-muted-foreground')}>
                    {item.icon}
                  </span>
                  <span>{item.label}</span>
                  {active && (
                    <span
                      aria-hidden="true"
                      className="absolute bottom-0 inset-x-0 h-[2px] bg-gradient-to-r from-primary via-primary to-gold"
                    />
                  )}
                </Link>
              );
            })}
          </nav>
          <span
            aria-hidden="true"
            className="pointer-events-none absolute inset-y-0 left-0 w-4 bg-gradient-to-r from-sidebar/90 to-transparent md:hidden"
          />
          <span
            aria-hidden="true"
            className="pointer-events-none absolute inset-y-0 right-0 w-6 bg-gradient-to-l from-sidebar/95 to-transparent md:hidden"
          />
        </div>
      </header>

      {/* Main Content — 100% edge-to-edge workspace with subtle ambient wash */}
      <main id="main-content" tabIndex={-1} className="flex-1 min-h-0 overflow-auto workspace-canvas flex flex-col focus:outline-none">
        <WsContext.Provider value={{ isConnected, events, addListener }}>
          {storageMode === 'memory' && <InMemoryBanner />}
          <div className="flex-1 min-h-0 flex flex-col">{children}</div>
        </WsContext.Provider>
      </main>
    </div>
  );
};
