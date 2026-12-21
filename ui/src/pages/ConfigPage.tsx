import { useState, useEffect, useCallback } from 'react';
import { useLocation } from 'react-router-dom';
import {
  Save,
  AlertCircle,
  CheckCircle2,
  FileCode,
  Server,
  Key,
  Database,
  Loader2,
  Users,
  Link2,
  CalendarClock,
  Webhook,
  BookOpen,
  PhoneCall,
} from 'lucide-react';
import { WorkspaceMembers } from '@/components/WorkspaceMembers';
import { ConnectorConnections } from '@/components/ConnectorConnections';
import { SchedulesPanel } from '@/components/SchedulesPanel';
import { TriggersPanel } from '@/components/TriggersPanel';
import { KnowledgePanel } from '@/components/KnowledgePanel';
import { VoiceSessionsPanel } from '@/components/VoiceSessionsPanel';
import { PageHeader, ErrorAlert } from '@/components/ui/primitives';
import { Skeleton } from '@/components/ui/Skeleton';
import api from '@/api/client';
import { cn } from '@/lib/utils';

export default function ConfigPage() {
  const location = useLocation();
  const [session, setSession] = useState<{
    role: string; workspaceId: string; memberId: string; membersEnabled: boolean; composeEditing: boolean;
  }>();
  const [error, setError] = useState('');
  const [activeSection, setActiveSection] = useState('');

  useEffect(() => {
    if (!session) return;
    const els = Array.from(document.querySelectorAll('[id^="settings-"]'));
    if (els.length === 0) return;
    const observer = new IntersectionObserver(
      (entries) => {
        const visible = entries
          .filter((e) => e.isIntersecting)
          .sort((a, b) => a.boundingClientRect.top - b.boundingClientRect.top);
        if (visible[0]?.target.id) {
          setActiveSection(visible[0].target.id.replace(/^settings-/, ''));
        }
      },
      { rootMargin: '-15% 0px -65% 0px', threshold: 0.05 }
    );
    els.forEach((el) => observer.observe(el));
    return () => observer.disconnect();
  }, [session]);

  useEffect(() => {
    if (!session || !location.hash) return;
    const target = document.getElementById(location.hash.slice(1));
    if (target) {
      requestAnimationFrame(() => target.scrollIntoView({ behavior: 'smooth', block: 'start' }));
    }
  }, [session, location.hash]);

  useEffect(() => {
    const controller = new AbortController();
    api.get('/session', { signal: controller.signal })
      .then(({ data }) => setSession(data))
      .catch((err) => { if (!controller.signal.aborted) setError(err.message); });
    return () => controller.abort();
  }, []);

  if (error) {
    return (
      <div className="px-6 sm:px-8 py-7 max-w-[1440px] w-full mx-auto">
        <ErrorAlert title="Unable to load settings" message={error} />
      </div>
    );
  }
  if (!session) {
    return (
      <div className="px-6 sm:px-8 py-7 max-w-[1440px] w-full mx-auto space-y-6" role="status" aria-label="Loading settings">
        <Skeleton className="h-12 w-72" />
        <div className="grid grid-cols-1 lg:grid-cols-12 gap-8">
          <div className="lg:col-span-3 editorial-card-static p-3 space-y-2">
            {Array.from({ length: 6 }).map((_, i) => <Skeleton key={i} className="h-10 w-full" />)}
          </div>
          <div className="lg:col-span-9 space-y-6">
            <Skeleton className="h-44 w-full" />
            <Skeleton className="h-64 w-full" />
          </div>
        </div>
      </div>
    );
  }

  const sections = [
    ...(session.membersEnabled && session.role === 'owner' ? [{ id: 'members', label: 'Members & RBAC', icon: <Users size={14} />, note: 'Keys, roles & SSO' }] : []),
    { id: 'connectors', label: 'Connected Accounts', icon: <Link2 size={14} />, note: 'OAuth & consent' },
    { id: 'schedules', label: 'Schedules', icon: <CalendarClock size={14} />, note: 'Cron & polling' },
    { id: 'triggers', label: 'Event Triggers', icon: <Webhook size={14} />, note: 'Signed webhooks' },
    { id: 'knowledge', label: 'Knowledge Corpus', icon: <BookOpen size={14} />, note: 'Scoped retrieval' },
    { id: 'voice', label: 'Voice Sessions', icon: <PhoneCall size={14} />, note: 'Consent & handoff' },
    ...(session.composeEditing ? [{ id: 'infrastructure', label: 'Infrastructure', icon: <Server size={14} />, note: 'Compose YAML' }] : []),
  ];

  return (
    <div className="px-6 sm:px-8 py-7 max-w-[1440px] w-full mx-auto space-y-7 animate-rise">
      <PageHeader
        eyebrow={`WORKSPACE / ${session.workspaceId.toUpperCase()}`}
        title="Workspace settings"
        description={`Signed in as ${session.memberId} (${session.role}). Manage access, connected accounts, automation triggers, knowledge, and voice controls.`}
      />

      {/* True 2-column Editorial Document Layout (all panels remain mounted for instant access & tests) */}
      <div className="grid grid-cols-1 lg:grid-cols-12 gap-8 items-start">
        <aside className="lg:col-span-3 lg:sticky lg:top-6 editorial-card-static overflow-hidden">
          <div className="px-4 py-2.5 border-b border-border bg-secondary/50 font-mono text-[10px] uppercase tracking-[0.14em] text-muted-foreground flex items-center gap-2">
            <span className="w-1.5 h-1.5 rounded-full bg-gold" aria-hidden="true" />
            Sections
          </div>
          <nav aria-label="Settings sections" className="p-2 space-y-0.5">
            {sections.map((s) => {
              const isActive = (activeSection || sections[0]?.id) === s.id;
              return (
                <a
                  key={s.id}
                  href={`#settings-${s.id}`}
                  onClick={() => setActiveSection(s.id)}
                  className={cn(
                    'flex items-start gap-2.5 px-2.5 py-2 rounded-sm border transition-all group',
                    isActive
                      ? 'bg-accent/70 border-primary/30 border-l-[3px] border-l-primary'
                      : 'border-transparent hover:border-border hover:bg-secondary/60'
                  )}
                >
                  <span
                    className={cn(
                      'mt-0.5 w-6 h-6 rounded-sm border flex items-center justify-center shrink-0 transition-colors',
                      isActive
                        ? 'bg-card border-primary/35 text-primary'
                        : 'bg-background border-border text-muted-foreground group-hover:text-primary group-hover:border-primary/30 group-hover:bg-accent'
                    )}
                  >
                    {s.icon}
                  </span>
                  <span className="min-w-0">
                    <span className={cn('block text-[13px] font-medium transition-colors', isActive ? 'text-primary' : 'text-foreground group-hover:text-primary')}>{s.label}</span>
                    <span className="block text-[11px] text-muted-foreground">{s.note}</span>
                  </span>
                </a>
              );
            })}
          </nav>
        </aside>

        <div className="lg:col-span-9 space-y-8">
          {session.membersEnabled && session.role === 'owner' && (
            <div id="settings-members" className="scroll-mt-6">
              <WorkspaceMembers />
            </div>
          )}
          {!session.membersEnabled && (
            <p className="rounded-md border border-border bg-secondary/50 px-4 py-3 text-xs text-muted-foreground">
              Set <code className="font-mono">API_KEY</code> on the server to manage workspace access and members.
            </p>
          )}
          <div id="settings-connectors" className="scroll-mt-6">
            <ConnectorConnections canManage={session.role === 'owner' || session.role === 'operator'} />
          </div>
          <div id="settings-schedules" className="scroll-mt-6">
            <SchedulesPanel canManage={session.role === 'owner' || session.role === 'operator'} />
          </div>
          <div id="settings-triggers" className="scroll-mt-6">
            <TriggersPanel canManage={session.role === 'owner' || session.role === 'operator'} />
          </div>
          <div id="settings-knowledge" className="scroll-mt-6">
            <KnowledgePanel canManage={session.role === 'owner' || session.role === 'builder'} />
          </div>
          <div id="settings-voice" className="scroll-mt-6">
            <VoiceSessionsPanel canManage={session.role === 'owner' || session.role === 'operator'} />
          </div>
          {session.composeEditing && (
            <div id="settings-infrastructure" className="scroll-mt-6">
              <InfrastructureSettings />
            </div>
          )}
        </div>
      </div>
    </div>
  );
}

function InfrastructureSettings() {
  const [composeContent, setComposeContent] = useState('');
  const [isLoading, setIsLoading] = useState(true);
  const [isSaving, setIsSaving] = useState(false);
  const [message, setMessage] = useState<{ type: 'success' | 'error'; text: string } | null>(null);

  const fetchCompose = useCallback(async () => {
    setIsLoading(true);
    setMessage(null);
    try {
      const response = await api.get('/config/compose');
      setComposeContent(typeof response.data === 'string' ? response.data : JSON.stringify(response.data, null, 2));
    } catch (error: unknown) {
      let msg = 'Failed to load docker-compose.yaml';
      const err = error as Record<string, unknown>;
      if (err.response && typeof err.response === 'object') {
        const resp = err.response as Record<string, unknown>;
        if (typeof resp.data === 'string') msg = resp.data;
      }
      setMessage({ type: 'error', text: msg });
    } finally {
      setIsLoading(false);
    }
  }, []);

  useEffect(() => {
    queueMicrotask(() => void fetchCompose());
  }, [fetchCompose]);

  const saveCompose = async () => {
    if (!composeContent.trim()) {
      setMessage({ type: 'error', text: 'Content cannot be empty.' });
      return;
    }
    setIsSaving(true);
    setMessage(null);
    try {
      await api.put('/config/compose', { content: composeContent });
      setMessage({ type: 'success', text: 'docker-compose.yaml saved successfully!' });
      setTimeout(() => setMessage(null), 5000);
    } catch (error: unknown) {
      let msg = 'Failed to save docker-compose.yaml';
      const err = error as Record<string, unknown>;
      if (err.response && typeof err.response === 'object') {
        const resp = err.response as Record<string, unknown>;
        if (resp.data && typeof resp.data === 'object') {
          const data = resp.data as Record<string, string>;
          if (data.error) msg = data.error;
        }
      }
      setMessage({ type: 'error', text: msg });
    } finally {
      setIsSaving(false);
    }
  };

  return (
    <section className="editorial-card-static p-6 space-y-5">
      <div>
        <h2 className="font-display text-xl font-medium text-foreground flex items-center gap-2">
          <Server size={17} className="text-primary" /> System Configuration
        </h2>
        <p className="text-xs text-muted-foreground mt-0.5">
          Edit local infrastructure definitions when Compose editing is explicitly enabled.
        </p>
      </div>

      <div className="space-y-3">
        <div className="flex flex-wrap gap-3 text-xs text-muted-foreground">
          <span className="inline-flex items-center gap-1.5"><Key size={13} /> Credentials managed via env / vault</span>
          <span className="inline-flex items-center gap-1.5"><Database size={13} /> Postgres recommended for production</span>
        </div>

        <div className="bg-card border border-border rounded-md overflow-hidden flex flex-col h-[500px]">
          <div className="bg-secondary/60 px-4 py-2.5 border-b border-border flex flex-wrap items-center justify-between gap-2">
            <div className="flex items-center gap-2">
              <FileCode size={14} className="text-muted-foreground" />
              <span className="font-mono text-xs font-medium text-foreground">docker-compose.yaml</span>
            </div>
            <div className="flex items-center gap-3">
              {message && (
                <div
                  className={cn(
                    'flex items-center gap-1.5 text-xs font-medium',
                    message.type === 'success' ? 'text-success-text' : 'text-danger-text'
                  )}
                >
                  {message.type === 'success' ? <CheckCircle2 size={14} /> : <AlertCircle size={14} />}
                  {message.text}
                </div>
              )}
              <button
                type="button"
                onClick={() => void saveCompose()}
                disabled={isSaving || isLoading}
                className="flex items-center gap-1.5 bg-primary text-primary-foreground px-3 py-1.5 rounded-md text-xs font-medium hover:bg-primary-hover transition-colors disabled:opacity-50"
              >
                <Save size={13} />
                {isSaving ? 'Saving…' : 'Apply Changes'}
              </button>
            </div>
          </div>

          <div className="flex-1 relative bg-console-bg">
            {isLoading ? (
              <div className="absolute inset-0 flex items-center justify-center">
                <Loader2 size={20} className="animate-spin text-primary" />
              </div>
            ) : (
              <textarea
                value={composeContent}
                onChange={(e) => setComposeContent(e.target.value)}
                className="w-full h-full p-4 font-mono text-[13px] bg-transparent text-console-fg focus:outline-none resize-none leading-relaxed"
                spellCheck={false}
              />
            )}
          </div>
        </div>
      </div>
    </section>
  );
}
