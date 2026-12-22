import { useEffect, useMemo, useState } from 'react';
import { useNavigate } from 'react-router-dom';
import * as Dialog from '@radix-ui/react-dialog';
import {
  X,
  Search,
  BookOpen,
  Copy,
  Check,
  ArrowRight,
  Keyboard,
  Sliders,
  Sparkles,
} from 'lucide-react';
import { ENV_VARS, HELP_TOPICS, KEYBOARD_SHORTCUTS, type HelpTopic } from '@/lib/searchCatalog';
import { toast } from '@/store/useToastStore';
import { cn } from '@/lib/utils';

export function HelpModal({
  open,
  initialTopicId,
  onClose,
}: {
  open: boolean;
  initialTopicId?: string;
  onClose: () => void;
}) {
  const navigate = useNavigate();
  const [activeId, setActiveId] = useState(initialTopicId ?? 'overview');
  const [query, setQuery] = useState('');
  const [copiedKey, setCopiedKey] = useState<string | null>(null);

  useEffect(() => {
    if (open) {
      queueMicrotask(() => {
        setActiveId(initialTopicId ?? 'overview');
        setQuery('');
      });
    }
  }, [open, initialTopicId]);

  useEffect(() => {
    if (!open) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') onClose();
    };
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, [open, onClose]);

  const q = query.trim().toLowerCase();

  const matchingTopics = useMemo(() => {
    if (!q) return HELP_TOPICS;
    const tokens = q.split(/\s+/).filter(Boolean);
    return HELP_TOPICS.filter((topic) => {
      const hay = `${topic.title} ${topic.summary} ${topic.keywords.join(' ')} ${(topic.steps ?? []).join(' ')} ${(topic.notes ?? []).join(' ')}`.toLowerCase();
      return tokens.every((t) => hay.includes(t));
    });
  }, [q]);

  const matchingEnv = useMemo(() => {
    if (!q) return ENV_VARS;
    const tokens = q.split(/\s+/).filter(Boolean);
    return ENV_VARS.filter((v) => {
      const hay = `${v.name} ${v.section} ${v.description} ${v.defaultValue ?? ''} ${v.keywords.join(' ')}`.toLowerCase();
      return tokens.every((t) => hay.includes(t));
    });
  }, [q]);

  const activeTopic: HelpTopic | undefined =
    matchingTopics.find((t) => t.id === activeId) ?? matchingTopics[0] ?? HELP_TOPICS.find((t) => t.id === activeId);

  const copyEnv = async (name: string) => {
    try {
      await navigator.clipboard.writeText(name);
      setCopiedKey(name);
      toast.success(`Copied ${name}`);
      setTimeout(() => setCopiedKey((c) => (c === name ? null : c)), 1500);
    } catch {
      toast.info(name);
    }
  };

  const openRoute = (to: string) => {
    onClose();
    navigate(to);
  };

  return (
    <Dialog.Root open={open} onOpenChange={(next) => { if (!next) onClose(); }}>
      <Dialog.Portal>
        <Dialog.Overlay className="fixed inset-0 z-[110] bg-black/45 backdrop-blur-[2px]" />
        <Dialog.Content
          aria-label="Help & Reference Guide"
          aria-describedby={undefined}
          onCloseAutoFocus={(e) => e.preventDefault()}
          className="fixed left-1/2 top-1/2 z-[111] -translate-x-1/2 -translate-y-1/2 w-[calc(100%-2rem)] max-w-4xl max-h-[84vh] rounded-md border border-border-strong bg-popover shadow-[var(--shadow-elevated)] overflow-hidden flex flex-col animate-rise focus:outline-none"
        >
          <Dialog.Title className="sr-only">Help &amp; Reference Guide</Dialog.Title>
          <div className="h-[3px] w-full bg-gradient-to-r from-primary via-gold to-primary shrink-0" />

        {/* Header + Embedded Help Search */}
        <div className="px-5 py-3.5 border-b border-border bg-secondary/45 flex flex-wrap items-center justify-between gap-3 shrink-0">
          <div className="flex items-center gap-2.5">
            <span className="w-7 h-7 rounded-sm bg-accent border border-primary/25 text-primary flex items-center justify-center">
              <BookOpen size={14} />
            </span>
            <div>
              <h2 className="font-display text-lg font-medium leading-none text-foreground">
                Help &amp; Reference
              </h2>
              <p className="font-mono text-[9.5px] uppercase tracking-[0.12em] text-muted-foreground mt-1">
                Guides · Configuration &amp; ENV · Shortcuts
              </p>
            </div>
          </div>

          <div className="flex items-center gap-2 flex-1 sm:flex-initial justify-end">
            <div className="relative flex-1 sm:w-64">
              <Search size={13} className="absolute left-2.5 top-2 text-muted-foreground" />
              <input
                value={query}
                onChange={(e) => setQuery(e.target.value)}
                placeholder="Search help or ENV vars…"
                className="h-8 w-full rounded-md border border-input bg-card pl-8 pr-3 text-xs text-foreground placeholder:text-muted-foreground focus:outline-none focus:border-primary focus:ring-2 focus:ring-primary/20"
              />
            </div>
            <button
              type="button"
              onClick={onClose}
              aria-label="Close help"
              className="p-1.5 rounded-md border border-border bg-card text-muted-foreground hover:text-foreground hover:bg-secondary transition-colors"
            >
              <X size={15} />
            </button>
          </div>
        </div>

        {/* Body: 2-column Topic Rail + Reading Surface */}
        <div className="flex-1 min-h-0 grid grid-cols-1 md:grid-cols-12 overflow-hidden">
          <nav
            aria-label="Help topics"
            className="md:col-span-4 lg:col-span-3 border-b md:border-b-0 md:border-r border-border bg-sidebar/70 overflow-y-auto p-2.5 space-y-0.5 max-h-48 md:max-h-none"
          >
            {matchingTopics.length === 0 && (
              <p className="px-3 py-2 text-xs text-muted-foreground">No matching guides.</p>
            )}
            {matchingTopics.map((topic) => {
              const selected = activeTopic?.id === topic.id;
              return (
                <button
                  key={topic.id}
                  type="button"
                  onClick={() => setActiveId(topic.id)}
                  className={cn(
                    'w-full text-left px-3 py-2 rounded-sm border transition-all text-xs',
                    selected
                      ? 'bg-card border-border-strong border-l-[3px] border-l-primary text-foreground font-medium shadow-2xs'
                      : 'border-transparent text-muted-foreground hover:text-foreground hover:bg-secondary/60'
                  )}
                >
                  <div className="truncate">{topic.title}</div>
                  {topic.id === 'env' && (
                    <div className="font-mono text-[9.5px] text-warning-text mt-0.5">
                      {ENV_VARS.length} variables
                    </div>
                  )}
                </button>
              );
            })}
          </nav>

          <div className="md:col-span-8 lg:col-span-9 overflow-y-auto p-6 space-y-6 bg-background/60">
            {q && matchingEnv.length > 0 && activeTopic?.id !== 'env' && (
              <div className="rounded-md border border-gold-border bg-gold-soft/60 p-3.5 space-y-2">
                <div className="font-mono text-[10px] uppercase tracking-[0.12em] text-warning-text font-semibold flex items-center gap-1.5">
                  <Sliders size={12} /> Matching ENV variables ({matchingEnv.length})
                </div>
                <div className="flex flex-wrap gap-1.5">
                  {matchingEnv.slice(0, 8).map((v) => (
                    <button
                      key={v.name}
                      type="button"
                      onClick={() => setActiveId('env')}
                      className="font-mono text-[10.5px] px-2 py-0.5 rounded-sm border border-gold-border bg-card text-foreground hover:bg-secondary transition-colors"
                    >
                      {v.name}
                    </button>
                  ))}
                </div>
              </div>
            )}

            {activeTopic && (
              <div className="space-y-5">
                <div className="border-b border-border pb-4 space-y-1.5">
                  <div className="inline-flex items-center gap-2 font-mono text-[10px] uppercase tracking-[0.14em] text-muted-foreground">
                    <span className="w-3 h-px bg-gold inline-block" aria-hidden="true" />
                    Guide
                  </div>
                  <h3 className="font-display text-2xl font-medium text-foreground">
                    {activeTopic.title}
                  </h3>
                  <p className="text-[13px] text-muted-foreground leading-relaxed">
                    {activeTopic.summary}
                  </p>
                </div>

                {activeTopic.steps && activeTopic.steps.length > 0 && (
                  <ol className="space-y-2.5">
                    {activeTopic.steps.map((step, i) => (
                      <li key={i} className="editorial-card-static px-4 py-3 flex items-start gap-3 text-[13px] text-foreground leading-relaxed">
                        <span className="w-5 h-5 rounded-sm bg-accent border border-primary/25 text-primary font-mono text-[10px] font-semibold flex items-center justify-center shrink-0 mt-0.5 tabular-nums">
                          {i + 1}
                        </span>
                        <span>{step}</span>
                      </li>
                    ))}
                  </ol>
                )}

                {activeTopic.notes && activeTopic.notes.length > 0 && (
                  <div className="rounded-md border border-border bg-secondary/45 p-4 space-y-2">
                    <div className="font-mono text-[10px] uppercase tracking-[0.12em] text-muted-foreground font-semibold flex items-center gap-1.5">
                      <Sparkles size={12} className="text-gold" /> Notes
                    </div>
                    <ul className="space-y-1.5 text-xs text-muted-foreground list-disc list-inside leading-relaxed">
                      {activeTopic.notes.map((note, i) => (
                        <li key={i}>{note}</li>
                      ))}
                    </ul>
                  </div>
                )}

                {activeTopic.id === 'env' && (
                  <div className="space-y-3">
                    <div className="flex items-center justify-between">
                      <span className="font-mono text-[10px] uppercase tracking-[0.12em] text-muted-foreground font-semibold">
                        Environment Variables ({matchingEnv.length})
                      </span>
                      <span className="text-[11px] text-muted-foreground">Click any name to copy</span>
                    </div>
                    <div className="space-y-2">
                      {matchingEnv.map((envVar) => (
                        <div key={envVar.name} className="editorial-card-static px-4 py-3 flex items-start justify-between gap-3">
                          <div className="min-w-0 space-y-1">
                            <div className="flex flex-wrap items-center gap-2">
                              <button
                                type="button"
                                onClick={() => void copyEnv(envVar.name)}
                                className="inline-flex items-center gap-1.5 font-mono text-xs font-semibold text-primary hover:underline"
                              >
                                {envVar.name}
                                {copiedKey === envVar.name ? <Check size={12} className="text-success-text" /> : <Copy size={11} className="opacity-70" />}
                              </button>
                              <span className="font-mono text-[9.5px] uppercase tracking-wider px-1.5 py-0.5 rounded-sm bg-secondary border border-border text-muted-foreground">
                                {envVar.section}
                              </span>
                              {envVar.defaultValue && (
                                <span className="font-mono text-[10px] text-muted-foreground">
                                  default: <code className="text-foreground">{envVar.defaultValue}</code>
                                </span>
                              )}
                            </div>
                            <p className="text-xs text-muted-foreground leading-relaxed">{envVar.description}</p>
                          </div>
                        </div>
                      ))}
                      {matchingEnv.length === 0 && (
                        <p className="text-xs text-muted-foreground py-4">No environment variables match “{query}”.</p>
                      )}
                    </div>
                  </div>
                )}

                {activeTopic.id === 'shortcuts' && (
                  <div className="editorial-card-static overflow-hidden divide-y divide-border">
                    {KEYBOARD_SHORTCUTS.map((sc) => (
                      <div key={sc.keys} className="px-4 py-3 flex items-center justify-between gap-4 text-xs">
                        <span className="text-foreground flex items-center gap-2">
                          <Keyboard size={13} className="text-muted-foreground" />
                          {sc.action}
                        </span>
                        <kbd className="font-mono text-[10.5px] px-2 py-0.5 rounded-sm border border-border-strong bg-secondary text-foreground shrink-0">
                          {sc.keys}
                        </kbd>
                      </div>
                    ))}
                  </div>
                )}

                {activeTopic.cta && (
                  <div className="pt-2">
                    <button
                      type="button"
                      onClick={() => openRoute(activeTopic.cta!.to)}
                      className="btn-primary inline-flex items-center gap-2 h-8 px-3.5 rounded-md bg-primary text-primary-foreground text-xs font-medium hover:bg-primary-hover transition-all"
                    >
                      {activeTopic.cta.label}
                      <ArrowRight size={13} />
                    </button>
                  </div>
                )}
              </div>
            )}
          </div>
        </div>
        </Dialog.Content>
      </Dialog.Portal>
    </Dialog.Root>
  );
}

