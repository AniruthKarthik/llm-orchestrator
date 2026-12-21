import api from '@/api/client';
import { useWorkflowStore } from '@/store/useWorkflowStore';
import { PageHeader, StatusBadge, ErrorAlert, EmptyState } from '@/components/ui/primitives';
import { HardDrive, Cpu, Globe, Loader2, AlertCircle, Shield } from 'lucide-react';
import { useEffect, useState } from 'react';

interface ModelConnectionView {
  id: string;
  provider: string;
  accountType: string;
  privacy: string;
  entitlementStatus: string;
  entitlementMessage?: string;
  endpoint?: string;
  models?: string[];
  allowedFallbacks?: string[];
  costPer1kUsd?: number;
  maxLatencyMs?: number;
  enabled: boolean;
}

export default function ProvidersPage() {
  const { providers, fetchProviders } = useWorkflowStore();
  const [connections, setConnections] = useState<ModelConnectionView[]>([]);

  useEffect(() => {
    fetchProviders();
    api
      .get<ModelConnectionView[]>('/models/connections')
      .then((res) => setConnections(Array.isArray(res.data) ? res.data : []))
      .catch(() => setConnections([]));
  }, [fetchProviders]);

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
        <div>
          <div className="font-mono text-[10px] uppercase tracking-[0.12em] text-muted-foreground">Routing Policy</div>
          <h2 className="font-display text-xl font-medium text-foreground flex items-center gap-2 mt-0.5">
            <Shield size={17} className="text-primary" /> Workspace Model Connections
          </h2>
        </div>
        {connections.length === 0 ? (
          <div className="p-8 text-center bg-card border border-dashed border-border rounded-md text-xs text-muted-foreground">
            No workspace model connections configured yet.
          </div>
        ) : (
          <div className="grid grid-cols-1 md:grid-cols-2 lg:grid-cols-3 gap-4">
            {connections.map((c) => (
              <div key={c.id} className="bg-card border border-border rounded-md p-4 space-y-2.5 text-xs">
                <div className="flex items-center justify-between gap-2">
                  <span className="font-display text-base font-medium text-foreground">{c.id}</span>
                  <StatusBadge status={c.entitlementStatus} />
                </div>
                <div className="flex flex-wrap gap-x-3 gap-y-1 text-muted-foreground font-mono text-[11px]">
                  <span>{c.provider}</span>
                  <span>·</span>
                  <span>{c.accountType}</span>
                  <span>·</span>
                  <span>{c.privacy}</span>
                </div>
                {c.endpoint && <div className="font-mono text-[11px] truncate text-muted-foreground">{c.endpoint}</div>}
                {c.entitlementMessage && <div className="text-muted-foreground">{c.entitlementMessage}</div>}
                {c.allowedFallbacks && c.allowedFallbacks.length > 0 && (
                  <div className="text-muted-foreground font-mono text-[11px]">
                    Fallbacks: {c.allowedFallbacks.join(' → ')}
                  </div>
                )}
              </div>
            ))}
          </div>
        )}
      </div>
    </div>
  );
}
