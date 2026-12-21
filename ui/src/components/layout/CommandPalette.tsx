import { useEffect, useState } from 'react';
import { useNavigate } from 'react-router-dom';
import {
  Search,
  LayoutDashboard,
  GitBranch,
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
} from 'lucide-react';
import { useTheme } from '@/hooks/useTheme';

interface CommandItem {
  id: string;
  label: string;
  group: string;
  icon: React.ReactNode;
  action: () => void;
}

export function CommandPalette({ open, onClose }: { open: boolean; onClose: () => void }) {
  const navigate = useNavigate();
  const { theme, toggleTheme } = useTheme();
  const [query, setQuery] = useState('');

  useEffect(() => {
    if (!open) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') onClose();
    };
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, [open, onClose]);

  if (!open) return null;

  const go = (to: string) => {
    navigate(to);
    setQuery('');
    onClose();
  };

  const items: CommandItem[] = [
    { id: 'new', label: 'Create new workflow', group: 'Actions', icon: <Plus size={14} />, action: () => go('/workflows/new') },
    { id: 'theme', label: theme === 'light' ? 'Switch to dark theme' : 'Switch to light theme', group: 'Actions', icon: theme === 'light' ? <Moon size={14} /> : <Sun size={14} />, action: () => { toggleTheme(); onClose(); } },
    { id: 'dash', label: 'Dashboard', group: 'Pages', icon: <LayoutDashboard size={14} />, action: () => go('/') },
    { id: 'wf', label: 'Workflows', group: 'Pages', icon: <GitBranch size={14} />, action: () => go('/workflows') },
    { id: 'tpl', label: 'Templates', group: 'Pages', icon: <Package size={14} />, action: () => go('/templates') },
    { id: 'exec', label: 'Executions', group: 'Pages', icon: <Activity size={14} />, action: () => go('/executions') },
    { id: 'q', label: 'Queues & Tasks', group: 'Pages', icon: <ListTodo size={14} />, action: () => go('/queues') },
    { id: 'ag', label: 'Agents', group: 'Pages', icon: <Users size={14} />, action: () => go('/agents') },
    { id: 'prov', label: 'Providers', group: 'Pages', icon: <HardDrive size={14} />, action: () => go('/providers') },
    { id: 'art', label: 'Artifacts & Memory', group: 'Pages', icon: <Database size={14} />, action: () => go('/artifacts') },
    { id: 'cfg', label: 'Settings', group: 'Pages', icon: <Settings size={14} />, action: () => go('/config') },
  ];

  const q = query.trim().toLowerCase();
  const visible = q ? items.filter((i) => i.label.toLowerCase().includes(q) || i.group.toLowerCase().includes(q)) : items;

  return (
    <div
      className="fixed inset-0 z-[100] bg-black/40 backdrop-blur-[2px] flex items-start justify-center pt-[14vh] px-4"
      onClick={onClose}
    >
      <div
        role="dialog"
        aria-modal="true"
        aria-label="Quick navigation"
        className="w-full max-w-lg rounded-md border border-border-strong bg-popover shadow-2xl overflow-hidden"
        onClick={(e) => e.stopPropagation()}
      >
        <div className="flex items-center gap-2.5 px-4 py-3 border-b border-border">
          <Search size={15} className="text-muted-foreground shrink-0" />
          <input
            autoFocus
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            placeholder="Jump to page or action…"
            className="flex-1 bg-transparent text-sm text-foreground placeholder:text-muted-foreground focus:outline-none"
          />
          <kbd className="font-mono text-[10px] px-1.5 py-0.5 rounded-sm border border-border bg-secondary text-muted-foreground">
            ESC
          </kbd>
        </div>
        <div className="max-h-80 overflow-y-auto py-2">
          {visible.length === 0 ? (
            <p className="px-4 py-6 text-center text-xs text-muted-foreground">No matching pages or actions.</p>
          ) : (
            visible.map((item) => (
              <button
                key={item.id}
                type="button"
                onClick={item.action}
                className="w-full px-4 py-2 flex items-center justify-between gap-3 text-left text-sm text-foreground hover:bg-accent hover:text-accent-foreground transition-colors"
              >
                <span className="flex items-center gap-2.5">
                  <span className="text-muted-foreground">{item.icon}</span>
                  <span>{item.label}</span>
                </span>
                <span className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
                  {item.group}
                </span>
              </button>
            ))
          )}
        </div>
      </div>
    </div>
  );
}
