import axios from 'axios';
import api from '@/api/client';
import { useWorkflowStore } from '@/store/useWorkflowStore';
import { useSession } from '@/context/SessionContext';
import { toast } from '@/store/useToastStore';
import { PageHeader, StatusBadge, ErrorAlert, EmptyState } from '@/components/ui/primitives';
import { ConfirmDialog } from '@/components/ui/ConfirmDialog';
import { ModelConnectionDialog } from '@/components/ModelConnectionDialog';
import { ModelRoutingPanel } from '@/components/ModelRoutingPanel';
import {
  CAPABILITY_OPTIONS,
  privacyBadgeLabel,
  privacyBadgeTone,
  type ModelConnection,
} from '@/types/models';
import {
  HardDrive,
  Cpu,
  Globe,
  Loader2,
  AlertCircle,
  Shield,
  Plus,
  Pencil,
  Trash2,
  CheckCircle2,
  Lock,
} from 'lucide-react';
import { useCallback, useEffect, useState } from 'react';

export default function ProvidersPage() {
  const { providers, fetchProviders } = useWorkflowStore();
  const session = useSession();
  const isOwner = session.role === 'owner';

  const [connections, setConnections] = useState<ModelConnection[]>([]);
  const [connLoading, setConnLoading] = useState(true);
  const [connError, setConnError] = useState('');
  const [dialogOpen, setDialogOpen] = useState(false);
  const [editing, setEditing] = useState<ModelConnection | null>(null);
  const [verifyingId, setVerifyingId] = useState<string | null>(null);
  const [deleting, setDeleting] = useState<ModelConnection | null>(null);
  const [actionError, setActionError] = useState('');

  const fetchConnections = useCallback(async () => {
    setConnLoading(true);
    setConnError('');
    try {
      const res = await api.get<ModelConnection[]>('/models/connections');
      setConnections(Array.isArray(res.data) ? res.data : []);
    } catch (err) {
      setConnError(err instanceof Error ? err.message : 'Failed to load workspace model connections.');
    } finally {
      setConnLoading(false);
    }
  }, []);

  useEffect(() => {
    fetchProviders();
    const controller = new AbortController();
    api
      .get<ModelConnection[]>('/models/connections', { signal: controller.signal })
      .then((res) => {
        setConnections(Array.isArray(res.data) ? res.data : []);
        setConnError('');
      })
      .catch((err) => {
        if (!controller.signal.aborted) {
          setConnError(err instanceof Error ? err.message : 'Failed to load workspace model connections.');
        }
      })
      .finally(() => {
        if (!controller.signal.aborted) setConnLoading(false);
      });
    return () => controller.abort();
  }, [fetchProviders]);

  function openCreate() {
    setActionError('');
    setEditing(null);
    setDialogOpen(true);
  }

  function openEdit(conn: ModelConnection) {
    setActionError('');
    setEditing(conn);
    setDialogOpen(true);
  }

  function handleSaved(saved: ModelConnection, isNew: boolean) {
    setConnections((prev) => {
      const exists = prev.some((c) => c.id === saved.id);
      const next = exists ? prev.map((c) => (c.id === saved.id ? saved : c)) : [...prev, saved];
      return next.sort((a, b) => a.id.localeCompare(b.id));
    });
    toast.success(isNew ? `Created connection ${saved.id}.` : `Updated connection ${saved.id}.`);
  }

  async function handleVerify(conn: ModelConnection) {
    setVerifyingId(conn.id);
    setActionError('');
    try {
      const { data } = await api.post<ModelConnection>(
        `/models/connections/${encodeURIComponent(conn.id)}/verify`
      );
      setConnections((prev) => prev.map((c) => (c.id === data.id ? data : c)));
      toast.success(`Verified ${data.id} (${data.entitlementStatus}).`);
    } catch (err) {
      if (axios.isAxiosError(err)) {
        const body = err.response?.data as { connection?: ModelConnection; error?: string } | undefined;
        if (body?.connection) {
          setConnections((prev) =>
            prev.map((c) => (c.id === body.connection!.id ? body.connection! : c))
          );
        }
      }
      const message = err instanceof Error ? err.message : `Failed to verify ${conn.id}.`;
      setActionError(message);
      toast.error(message);
    } finally {
      setVerifyingId(null);
    }
  }

  async function handleDelete(conn: ModelConnection) {
    setActionError('');
    try {
      await api.delete(`/models/connections/${encodeURIComponent(conn.id)}`);
      setConnections((prev) => prev.filter((c) => c.id !== conn.id));
      toast.success(`Deleted connection ${conn.id}.`);
    } catch (err) {
      const message = err instanceof Error ? err.message : `Failed to delete ${conn.id}.`;
      setActionError(message);
      toast.error(message);
    }
  }

  if (providers.isLoading) {
    return (
      <div className="px-6 sm:px-8 py-7 max-w-[1440px] w-full mx-auto flex justify-center items-center h-[50vh]">
        <Loader2 className="animate-spin h-6 w-6 text-primary" />
      </div>
    );
  }

  if (providers.error) {
    return (
      <div className="px-6 sm:px-8 py-7 max-w-[1440px] w-full mx-auto">
        <ErrorAlert title="Failed to Load Providers" message={providers.error} onRetry={fetchProviders} />
      </div>
    );
  }

  return (
    <div className="px-6 sm:px-8 py-7 max-w-[1440px] w-full mx-auto space-y-8 animate-rise">
      <PageHeader
        eyebrow="INFRASTRUCTURE / INFERENCE"
        title="AI Infrastructure Providers"
        description="Registered LLM adapters, discovered model catalogs, and workspace-scoped routing connections."
      />

      {providers.data.length === 0 ? (
        <div className="bg-card border border-dashed border-border rounded-md">
          <EmptyState
            icon={<HardDrive size={20} />}
            title="No active providers detected"
            description="Set a provider API key (e.g. GROQ_API_KEY, OPENAI_API_KEY) or LOCAL_LLM_URL and restart the server."
          />
        </div>
      ) : (
        <div className="grid grid-cols-1 md:grid-cols-2 lg:grid-cols-3 gap-5">
          {providers.data.map((p) => (
            <div key={p.name} className="editorial-card flex flex-col overflow-hidden">
              <span aria-hidden="true" className="h-[2px] w-full bg-gradient-to-r from-primary via-primary/60 to-gold" />
              <div className="px-5 py-3.5 border-b border-border bg-secondary/50 flex items-center justify-between gap-2">
                <div className="flex items-center gap-2.5">
                  <span className="w-7 h-7 rounded-sm bg-accent border border-primary/25 text-primary flex items-center justify-center">
                    <Globe size={14} />
                  </span>
                  <h3 className="font-display text-lg font-medium capitalize text-foreground">{p.name}</h3>
                </div>
                <StatusBadge tone="success">Configured</StatusBadge>
              </div>

              <div className="p-5 flex-1 space-y-3">
                <div className="font-mono text-[10px] font-semibold text-muted-foreground uppercase tracking-[0.12em] flex items-center gap-1.5">
                  <Cpu size={12} /> Models ({p.models.length})
                </div>
                {p.catalogError && (
                  <p role="status" className="text-xs text-warning-text bg-warning-bg border border-warning-border rounded-sm px-2.5 py-1.5">
                    {p.catalogError}
                  </p>
                )}
                {p.models.length === 0 ? (
                  <div className="flex items-center gap-2 text-xs text-warning-text bg-warning-bg border border-warning-border rounded-sm p-2.5">
                    <AlertCircle size={13} />
                    No models are available.
                  </div>
                ) : (
                  <div className="flex flex-wrap gap-1.5">
                    {p.models.map((m) => (
                      <span
                        key={m}
                        className="px-2 py-0.5 bg-secondary text-foreground text-[11px] font-mono rounded-sm border border-border"
                      >
                        {m}
                      </span>
                    ))}
                  </div>
                )}
              </div>
            </div>
          ))}
        </div>
      )}

      <div className="space-y-4 pt-4 border-t border-border">
        <div className="flex flex-col sm:flex-row sm:items-end justify-between gap-3">
          <div>
            <div className="font-mono text-[10px] uppercase tracking-[0.12em] text-muted-foreground">Routing Policy</div>
            <h2 className="font-display text-xl font-medium text-foreground flex items-center gap-2 mt-0.5">
              <Shield size={17} className="text-primary" /> Workspace Model Connections
            </h2>
          </div>
          {isOwner && (
            <button
              type="button"
              onClick={openCreate}
              className="h-8 px-3.5 rounded-md bg-primary text-primary-foreground text-xs font-medium hover:bg-primary-hover transition-colors inline-flex items-center gap-1.5 self-start sm:self-auto"
            >
              <Plus size={14} /> New connection
            </button>
          )}
        </div>

        {!isOwner && (
          <p className="text-xs text-muted-foreground bg-secondary/50 border border-border rounded-md px-3.5 py-2">
            Read-only view: creating, editing, verifying, or deleting workspace model connections requires the owner role.
          </p>
        )}

        {actionError && <ErrorAlert title="Connection Action Failed" message={actionError} />}

        {connLoading ? (
          <div className="p-8 flex justify-center items-center bg-card border border-border rounded-md">
            <Loader2 className="animate-spin h-5 w-5 text-primary" />
          </div>
        ) : connError ? (
          <ErrorAlert title="Failed to Load Connections" message={connError} onRetry={() => void fetchConnections()} />
        ) : connections.length === 0 ? (
          <div className="p-8 text-center bg-card border border-dashed border-border rounded-md text-xs text-muted-foreground">
            {isOwner
              ? 'No workspace model connections configured yet. Click "New connection" to add one.'
              : 'No workspace model connections configured yet.'}
          </div>
        ) : (
          <div className="grid grid-cols-1 md:grid-cols-2 lg:grid-cols-3 gap-4">
            {connections.map((c) => {
              const activeCaps = CAPABILITY_OPTIONS.filter((opt) => c.capabilities?.[opt.key]);
              const isLocalOnly = c.privacy === 'local_only';
              const isVerifying = verifyingId === c.id;
              return (
                <div
                  key={c.id}
                  className="bg-card border border-border rounded-md p-4 flex flex-col gap-3 text-xs"
                >
                  <div className="flex items-start justify-between gap-2">
                    <div className="min-w-0">
                      <div className="font-display text-base font-medium text-foreground truncate">{c.id}</div>
                      <div className="flex flex-wrap gap-x-2 gap-y-1 text-muted-foreground font-mono text-[11px] mt-0.5">
                        <span>{c.provider}</span>
                        <span>·</span>
                        <span>{c.accountType}</span>
                      </div>
                    </div>
                    <StatusBadge status={c.entitlementStatus} />
                  </div>

                  <div className="flex flex-wrap items-center gap-1.5">
                    <StatusBadge tone={privacyBadgeTone(c.privacy)}>
                      {privacyBadgeLabel(c.privacy)}
                    </StatusBadge>
                    <StatusBadge tone={c.enabled ? 'success' : 'neutral'}>
                      {c.enabled ? 'Enabled' : 'Disabled'}
                    </StatusBadge>
                  </div>

                  {isLocalOnly && (
                    <div className="flex items-center gap-1.5 text-[11px] text-warning-text bg-warning-bg border border-warning-border rounded-sm px-2 py-1">
                      <Lock size={11} className="shrink-0" />
                      <span>Local/private host only · no cloud fallback</span>
                    </div>
                  )}

                  {c.endpoint && (
                    <div className="font-mono text-[11px] truncate text-muted-foreground" title={c.endpoint}>
                      {c.endpoint}
                    </div>
                  )}

                  {c.credentialId && (
                    <div className="font-mono text-[11px] text-muted-foreground">
                      Vault key: <span className="text-foreground">{c.credentialId}</span>
                    </div>
                  )}

                  {c.models && c.models.length > 0 && (
                    <div className="flex flex-wrap gap-1">
                      {c.models.map((m) => (
                        <span
                          key={m}
                          className="px-1.5 py-0.5 bg-secondary text-foreground text-[10px] font-mono rounded-sm border border-border"
                        >
                          {m}
                        </span>
                      ))}
                    </div>
                  )}

                  {activeCaps.length > 0 && (
                    <div className="flex flex-wrap gap-1">
                      {activeCaps.map((opt) => (
                        <span
                          key={opt.key}
                          className="px-1.5 py-0.5 bg-accent/60 text-foreground text-[10px] font-mono rounded-sm border border-primary/20"
                        >
                          {opt.label}
                        </span>
                      ))}
                    </div>
                  )}

                  {(c.costPer1kUsd !== undefined || c.maxLatencyMs !== undefined || c.rateLimitRps !== undefined) && (
                    <div className="flex flex-wrap gap-x-3 gap-y-1 text-[11px] font-mono text-muted-foreground">
                      {c.costPer1kUsd !== undefined && <span>${c.costPer1kUsd}/1k</span>}
                      {c.maxLatencyMs !== undefined && c.maxLatencyMs > 0 && <span>≤{c.maxLatencyMs}ms</span>}
                      {c.rateLimitRps !== undefined && c.rateLimitRps > 0 && (
                        <span>{c.rateLimitRps} rps (burst {c.rateLimitBurst || 1})</span>
                      )}
                    </div>
                  )}

                  {c.entitlementMessage && (
                    <div className="text-muted-foreground break-words">{c.entitlementMessage}</div>
                  )}

                  {c.allowedFallbacks && c.allowedFallbacks.length > 0 && (
                    <div className="text-muted-foreground font-mono text-[11px]">
                      Fallbacks: {c.allowedFallbacks.join(' → ')}
                    </div>
                  )}

                  {isOwner && (
                    <div className="flex flex-wrap items-center gap-2 pt-2.5 mt-auto border-t border-border">
                      <button
                        type="button"
                        disabled={isVerifying}
                        onClick={() => void handleVerify(c)}
                        className="h-7 px-2.5 rounded-sm border border-border-strong bg-background text-[11px] font-medium text-foreground hover:bg-secondary transition-colors disabled:opacity-50 inline-flex items-center gap-1"
                      >
                        {isVerifying ? (
                          <Loader2 size={12} className="animate-spin" />
                        ) : (
                          <CheckCircle2 size={12} />
                        )}
                        Verify
                      </button>
                      <button
                        type="button"
                        onClick={() => openEdit(c)}
                        className="h-7 px-2.5 rounded-sm border border-border-strong bg-background text-[11px] font-medium text-foreground hover:bg-secondary transition-colors inline-flex items-center gap-1"
                      >
                        <Pencil size={12} /> Edit
                      </button>
                      <button
                        type="button"
                        onClick={() => setDeleting(c)}
                        className="h-7 px-2.5 rounded-sm border border-danger-border bg-danger-bg/60 text-[11px] font-medium text-danger-text hover:bg-danger-bg transition-colors inline-flex items-center gap-1 ml-auto"
                      >
                        <Trash2 size={12} /> Delete
                      </button>
                    </div>
                  )}
                </div>
              );
            })}
          </div>
        )}

        <ModelRoutingPanel connections={connections} />
      </div>

      <ModelConnectionDialog
        open={dialogOpen}
        editing={editing}
        existingConnections={connections}
        onOpenChange={setDialogOpen}
        onSaved={handleSaved}
      />

      <ConfirmDialog
        open={deleting !== null}
        title="Delete model connection?"
        description={
          deleting
            ? `Remove "${deleting.id}" from workspace model routing? Workflows referencing this connection ID may fail to route until updated.`
            : ''
        }
        confirmLabel="Delete connection"
        onOpenChange={(open) => {
          if (!open) setDeleting(null);
        }}
        onConfirm={() => {
          if (deleting) void handleDelete(deleting);
        }}
      />
    </div>
  );
}
