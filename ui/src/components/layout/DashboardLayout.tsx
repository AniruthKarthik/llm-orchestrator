import React, { useState, useEffect, useRef } from 'react';
import { Link, useLocation } from 'react-router-dom';
import {
  LayoutDashboard,
  GitBranch,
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
} from 'lucide-react';
import { cn } from '@/lib/utils';
import { useWebSocket } from '@/hooks/useWebSocket';
import { WsContext } from '@/context/WsContext';
import { useStorageMode } from '@/hooks/useStorageMode';
import { useTheme } from '@/hooks/useTheme';
import { InMemoryBanner } from '@/components/ui/InMemoryBanner';
import { CommandPalette } from '@/components/layout/CommandPalette';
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

  useEffect(() => {
    if (!open) return;
    const onClick = (e: MouseEvent) => {
      if (wrapRef.current && !wrapRef.current.contains(e.target as Node)) setOpen(false);
    };
    window.addEventListener('mousedown', onClick);
    return () => window.removeEventListener('mousedown', onClick);
  }, [open]);

  const total = usage?.totalTokens ?? 0;
  const prompt = usage?.totalPromptTokens ?? 0;
  const completion = usage?.totalCompletionTokens ?? 0;
  const byModel = usage?.byModel ?? [];

  return (
    <div ref={wrapRef} className="relative">
      <button
        type="button"
        onClick={() => setOpen((o) => !o)}
        aria-expanded={open}
        className="inline-flex items-center gap-1.5 h-8 px-2.5 rounded-md border border-border bg-card hover:bg-secondary text-xs font-medium text-foreground transition-colors"
      >
        <Coins size={13} className="text-warning-text" />
        <span className="hidden sm:inline text-muted-foreground">Token Usage</span>
        <span className="font-mono font-semibold tabular-nums">{total === 0 ? '—' : fmt(total)}</span>
      </button>

      {open && (
        <div className="absolute right-0 mt-2 w-64 rounded-md border border-border-strong bg-popover shadow-xl p-3.5 text-xs space-y-2.5 z-50">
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
  { icon: <HardDrive size={13} />, label: 'Providers', to: '/providers' },
  { icon: <Database size={13} />, label: 'Artifacts & Memory', to: '/artifacts' },
  { icon: <Settings size={13} />, label: 'Settings', to: '/config' },
];

export const DashboardLayout = ({ children }: { children: React.ReactNode }) => {
  const location = useLocation();
  const { isConnected, events, addListener } = useWebSocket();
  const storageMode = useStorageMode();
  const { theme, toggleTheme } = useTheme();
  const [cmdOpen, setCmdOpen] = useState(false);

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'k') {
        e.preventDefault();
        setCmdOpen((o) => !o);
      }
    };
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, []);

  React.useEffect(() => {
    return addListener((e) => {
      switch (e.type) {
        case 'WORKFLOW_STARTED':
          toast.info('Workflow execution started');
          break;
        case 'WORKFLOW_COMPLETED':
          toast.success('Workflow completed successfully');
          break;
        case 'WORKFLOW_FAILED': {
          const error = e.payload?.error;
          toast.error(`Workflow failed: ${typeof error === 'string' ? error : 'Unknown error'}`);
          break;
        }
        case 'TASK_FAILED': {
          const error = e.payload?.error;
          toast.error(`Task ${e.taskId} failed: ${typeof error === 'string' ? error : 'Unknown error'}`);
          break;
        }
        case 'TASK_WAITING_FOR_APPROVAL':
          toast.warning(`Task ${e.taskId} requires manual approval`);
          break;
      }
    });
  }, [addListener]);

  const isRouteActive = (to: string) =>
    location.pathname === to || (to !== '/' && location.pathname.startsWith(to));

  return (
    <div className="min-h-screen h-screen flex flex-col bg-background overflow-hidden text-sm">
      <CommandPalette open={cmdOpen} onClose={() => setCmdOpen(false)} />

      {/* Dual-tier full-width Editorial Masthead (no permanent left sidebar) */}
      <header
        className="bg-card/95 backdrop-blur-md shrink-0 z-30 relative"
        style={{ boxShadow: 'var(--shadow-masthead)' }}
      >
        <span
          aria-hidden="true"
          className="absolute inset-x-0 top-0 h-[2px] bg-gradient-to-r from-primary via-gold to-primary opacity-80"
        />
        {/* Tier 1: Brand + Command Search + Actions */}
        <div className="h-14 px-4 sm:px-6 flex items-center justify-between gap-4 border-b border-border/75">
          <div className="flex items-center gap-3 min-w-0">
            <Link to="/" className="flex items-center gap-2.5 group shrink-0">
              <div className="w-8 h-8 rounded-sm bg-gradient-to-br from-primary to-primary-hover text-primary-foreground flex items-center justify-center shadow-[var(--shadow-primary)] ring-1 ring-white/15 group-hover:scale-[1.03] transition-transform">
                <Layers size={15} />
              </div>
              <div className="flex flex-col leading-none">
                <span className="font-display text-[17px] font-semibold tracking-tight text-foreground">
                  LLM Orchestrator
                </span>
                <span className="font-mono text-[8.5px] uppercase tracking-[0.2em] text-muted-foreground mt-0.5 hidden sm:block">
                  Atelier Control Room
                </span>
              </div>
            </Link>
            <span className="hidden md:inline-block h-5 w-px bg-border" aria-hidden="true" />
            <span
              title={isConnected ? 'Real-time event stream connected' : 'Real-time event stream disconnected'}
              className={cn(
                'hidden sm:inline-flex items-center gap-1.5 font-mono text-[10px] font-medium uppercase tracking-[0.1em] px-2.5 py-0.5 rounded-sm border shadow-[inset_0_1px_0_rgba(255,255,255,0.3)]',
                isConnected
                  ? 'bg-success-bg border-success-border text-success-text'
                  : 'bg-danger-bg border-danger-border text-danger-text'
              )}
            >
              <span
                className={cn(
                  'w-1.5 h-1.5 rounded-full',
                  isConnected ? 'bg-success-text animate-pulse' : 'bg-danger-text'
                )}
              />
              {isConnected ? 'Live' : 'Offline'}
            </span>
          </div>

          {/* Center Quick Jump trigger */}
          <button
            type="button"
            onClick={() => setCmdOpen(true)}
            className="hidden lg:flex items-center justify-between gap-6 h-8 w-80 px-3 rounded-md border border-input bg-background/80 hover:bg-card hover:border-border-strong text-xs text-muted-foreground transition-all shadow-[inset_0_1px_2px_rgba(25,23,20,0.04)]"
          >
            <span className="inline-flex items-center gap-2">
              <Search size={13} className="text-primary/80" />
              Jump to page or action…
            </span>
            <kbd className="font-mono text-[10px] px-1.5 py-0.5 rounded-sm border border-border-strong/70 bg-card text-muted-foreground shadow-2xs">
              ⌘K
            </kbd>
          </button>

          {/* Right Utilities */}
          <div className="flex items-center gap-2 shrink-0">
            <button
              type="button"
              onClick={() => setCmdOpen(true)}
              aria-label="Open quick navigation"
              className="lg:hidden inline-flex items-center justify-center h-8 w-8 rounded-md border border-border bg-card text-muted-foreground hover:text-foreground hover:bg-secondary transition-colors"
            >
              <Search size={14} />
            </button>

            <TokenUsagePopover />

            <button
              type="button"
              onClick={toggleTheme}
              aria-label={theme === 'light' ? 'Switch to dark mode' : 'Switch to light mode'}
              title={theme === 'light' ? 'Switch to dark mode' : 'Switch to light mode'}
              className="inline-flex items-center gap-1.5 h-8 px-2.5 rounded-md text-xs font-medium text-muted-foreground hover:text-foreground hover:bg-secondary transition-all border border-border bg-card shadow-[var(--shadow-card)]"
            >
              {theme === 'light' ? <Moon size={13} className="text-gold" /> : <Sun size={13} className="text-gold" />}
              <span className="hidden md:inline">{theme === 'light' ? 'Dark' : 'Light'}</span>
            </button>

            {!['/', '/workflows', '/workflows/new'].includes(location.pathname) && (
              <Link
                to="/workflows/new"
                className="btn-primary inline-flex items-center gap-1.5 h-8 px-3.5 rounded-md bg-primary text-primary-foreground text-xs font-medium hover:bg-primary-hover transition-all"
              >
                <Plus size={13} />
                <span className="hidden sm:inline">New workflow</span>
              </Link>
            )}
          </div>
        </div>

        {/* Tier 2: Horizontal Underline Navigation Rail */}
        <nav
          aria-label="Primary navigation"
          className="px-4 sm:px-6 flex items-center gap-1 overflow-x-auto h-10 bg-sidebar/85"
        >
          {navItems.map((item) => {
            const active = isRouteActive(item.to);
            return (
              <Link
                key={item.to}
                to={item.to}
                className={cn(
                  'relative h-full inline-flex items-center gap-1.5 px-3 text-[12px] font-medium whitespace-nowrap transition-all',
                  active
                    ? 'text-foreground bg-primary-soft/55'
                    : 'text-muted-foreground hover:text-foreground hover:bg-secondary/50'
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
      </header>

      {/* Main Content — 100% edge-to-edge workspace with subtle ambient wash */}
      <main className="flex-1 min-h-0 overflow-auto workspace-canvas flex flex-col">
        <WsContext.Provider value={{ isConnected, events, addListener }}>
          {storageMode === 'memory' && <InMemoryBanner />}
          <div className="flex-1 min-h-0 flex flex-col">{children}</div>
        </WsContext.Provider>
      </main>
    </div>
  );
};
