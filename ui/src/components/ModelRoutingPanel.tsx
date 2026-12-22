import { useState, type FormEvent } from 'react';
import { Route, Loader2, ArrowRight, ShieldAlert } from 'lucide-react';
import axios from 'axios';
import api from '@/api/client';
import { ErrorAlert, StatusBadge } from '@/components/ui/primitives';
import {
  CAPABILITY_OPTIONS,
  PRIVACY_TIERS,
  privacyBadgeLabel,
  privacyBadgeTone,
  type ModelConnection,
  type ModelRoutingPolicy,
  type ModelRoutingPrefer,
  type RouteDecision,
  type RouteRejection,
} from '@/types/models';

const fieldClass =
  'h-9 w-full rounded-md border border-input bg-background px-3 text-xs text-foreground placeholder:text-muted-foreground focus:outline-none focus:border-primary focus:ring-2 focus:ring-primary/20 transition-colors';
const labelClass = 'block font-mono text-[10px] font-medium uppercase tracking-[0.12em] text-muted-foreground mb-1';

export function ModelRoutingPanel({ connections }: { connections: ModelConnection[] }) {
  const [privacy, setPrivacy] = useState('');
  const [prefer, setPrefer] = useState<ModelRoutingPrefer>('cost');
  const [connectionId, setConnectionId] = useState('');
  const [maxLatencyMs, setMaxLatencyMs] = useState('');
  const [maxCostPer1kUsd, setMaxCostPer1kUsd] = useState('');
  const [requiredCapabilities, setRequiredCapabilities] = useState<string[]>([]);
  const [allowFallback, setAllowFallback] = useState(true);
  const [loading, setLoading] = useState(false);
  const [decision, setDecision] = useState<RouteDecision | null>(null);
  const [error, setError] = useState('');
  const [rejected, setRejected] = useState<RouteRejection[]>([]);

  function toggleCap(routeKey: string) {
    setRequiredCapabilities((prev) =>
      prev.includes(routeKey) ? prev.filter((item) => item !== routeKey) : [...prev, routeKey]
    );
  }

  async function handleTestRoute(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    setError('');
    setDecision(null);
    setRejected([]);

    const policy: ModelRoutingPolicy = {
      allowFallback,
      ...(privacy ? { privacy } : {}),
      ...(prefer ? { prefer } : {}),
      ...(connectionId ? { connectionId } : {}),
      ...(requiredCapabilities.length > 0 ? { requiredCapabilities } : {}),
    };
    if (maxLatencyMs.trim()) {
      const val = Number(maxLatencyMs);
      if (!Number.isInteger(val) || val < 0) {
        setError('Max latency (ms) must be a non-negative whole number.');
        return;
      }
      policy.maxLatencyMs = val;
    }
    if (maxCostPer1kUsd.trim()) {
      const val = Number(maxCostPer1kUsd);
      if (!Number.isFinite(val) || val < 0) {
        setError('Max cost per 1k USD must be a non-negative number.');
        return;
      }
      policy.maxCostPer1kUsd = val;
    }

    setLoading(true);
    try {
      const { data } = await api.post<RouteDecision>('/models/route', policy);
      setDecision(data);
      setRejected(data.rejected ?? []);
    } catch (err) {
      if (axios.isAxiosError(err)) {
        const body = err.response?.data as { error?: string; rejected?: RouteRejection[] } | undefined;
        setRejected(Array.isArray(body?.rejected) ? body.rejected : []);
      }
      setError(err instanceof Error ? err.message : 'Unable to evaluate routing policy.');
    } finally {
      setLoading(false);
    }
  }

  return (
    <section className="editorial-card-static p-5 space-y-4">
      <div>
        <div className="font-mono text-[10px] uppercase tracking-[0.12em] text-muted-foreground">
          Policy Simulator
        </div>
        <h3 className="font-display text-lg font-medium text-foreground flex items-center gap-2 mt-0.5">
          <Route size={16} className="text-primary" /> Test Routing Preferences
        </h3>
        <p className="text-xs text-muted-foreground mt-0.5">
          Dry-run a routing policy against current workspace connections, privacy ceilings, and fallback chains.
        </p>
      </div>

      <form onSubmit={handleTestRoute} className="space-y-4">
        <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-5 gap-3">
          <div>
            <label htmlFor="rt-privacy" className={labelClass}>Privacy Ceiling</label>
            <select
              id="rt-privacy"
              className={fieldClass}
              value={privacy}
              onChange={(e) => setPrivacy(e.target.value)}
            >
              <option value="">Any privacy tier</option>
              {PRIVACY_TIERS.map((t) => (
                <option key={t.value} value={t.value}>{t.value}</option>
              ))}
            </select>
          </div>
          <div>
            <label htmlFor="rt-prefer" className={labelClass}>Prefer</label>
            <select
              id="rt-prefer"
              className={fieldClass}
              value={prefer}
              onChange={(e) => setPrefer(e.target.value as ModelRoutingPrefer)}
            >
              <option value="cost">cost</option>
              <option value="latency">latency</option>
              <option value="privacy">privacy</option>
              <option value="">default</option>
            </select>
          </div>
          <div>
            <label htmlFor="rt-pin" className={labelClass}>Pin Connection</label>
            <select
              id="rt-pin"
              className={fieldClass}
              value={connectionId}
              onChange={(e) => setConnectionId(e.target.value)}
            >
              <option value="">Auto-select</option>
              {connections.map((c) => (
                <option key={c.id} value={c.id}>{c.id}</option>
              ))}
            </select>
          </div>
          <div>
            <label htmlFor="rt-latency" className={labelClass}>Max Latency (ms)</label>
            <input
              id="rt-latency"
              type="number"
              min={0}
              step={1}
              className={fieldClass}
              value={maxLatencyMs}
              onChange={(e) => setMaxLatencyMs(e.target.value)}
              placeholder="No limit"
            />
          </div>
          <div>
            <label htmlFor="rt-cost" className={labelClass}>Max Cost / 1k</label>
            <input
              id="rt-cost"
              type="number"
              min={0}
              step="any"
              className={fieldClass}
              value={maxCostPer1kUsd}
              onChange={(e) => setMaxCostPer1kUsd(e.target.value)}
              placeholder="No limit"
            />
          </div>
        </div>

        <div className="flex flex-wrap items-center justify-between gap-3">
          <div className="flex flex-wrap items-center gap-2">
            {CAPABILITY_OPTIONS.map((opt) => (
              <label
                key={opt.routeKey}
                className="inline-flex items-center gap-1.5 rounded-sm border border-border bg-secondary/40 px-2 py-1 text-[11px] font-mono text-foreground cursor-pointer hover:bg-secondary"
              >
                <input
                  type="checkbox"
                  checked={requiredCapabilities.includes(opt.routeKey)}
                  onChange={() => toggleCap(opt.routeKey)}
                  className="accent-primary"
                />
                {opt.routeKey}
              </label>
            ))}
          </div>

          <div className="flex items-center gap-3">
            <label className="inline-flex items-center gap-1.5 text-xs text-foreground cursor-pointer">
              <input
                type="checkbox"
                checked={allowFallback}
                onChange={(e) => setAllowFallback(e.target.checked)}
                className="accent-primary"
              />
              Allow fallback
            </label>
            <button
              type="submit"
              disabled={loading}
              className="h-8 px-3.5 rounded-md bg-primary text-primary-foreground text-xs font-medium hover:bg-primary-hover transition-colors disabled:opacity-50 inline-flex items-center gap-1.5"
            >
              {loading && <Loader2 size={13} className="animate-spin" />}
              Preview route
            </button>
          </div>
        </div>
      </form>

      {error && <ErrorAlert title="Routing Rejected" message={error} />}

      {decision && (
        <div className="rounded-md border border-success-border bg-success-bg/50 px-4 py-3 space-y-2 text-xs">
          <div className="flex flex-wrap items-center gap-2">
            <span className="font-mono text-[10px] uppercase tracking-[0.12em] text-success-text font-semibold">
              Selected
            </span>
            <span className="font-mono font-semibold text-foreground">{decision.selected}</span>
          </div>
          {decision.chain && decision.chain.length > 0 && (
            <div className="flex flex-wrap items-center gap-1.5 text-muted-foreground">
              <span className="font-mono text-[10px] uppercase tracking-[0.12em] mr-1">Chain:</span>
              {decision.chain.map((item, idx) => (
                <span key={item.id} className="inline-flex items-center gap-1.5">
                  {idx > 0 && <ArrowRight size={11} className="text-muted-foreground" />}
                  <span className="inline-flex items-center gap-1 rounded-sm border border-border bg-card px-2 py-0.5 font-mono text-[11px] text-foreground">
                    {item.id}
                    <StatusBadge tone={privacyBadgeTone(item.privacy)} className="text-[9px] px-1.5 py-0">
                      {privacyBadgeLabel(item.privacy)}
                    </StatusBadge>
                  </span>
                </span>
              ))}
            </div>
          )}
        </div>
      )}

      {rejected.length > 0 && (
        <div className="rounded-md border border-border bg-secondary/40 px-4 py-3 space-y-1.5 text-xs">
          <div className="font-mono text-[10px] uppercase tracking-[0.12em] text-muted-foreground font-semibold flex items-center gap-1.5">
            <ShieldAlert size={12} /> Rejected Candidates ({rejected.length})
          </div>
          <ul className="space-y-1">
            {rejected.map((r, idx) => (
              <li key={`${r.connectionId}-${idx}`} className="font-mono text-[11px] text-muted-foreground">
                <span className="text-foreground font-medium">{r.connectionId}</span>: {r.reason}
              </li>
            ))}
          </ul>
        </div>
      )}
    </section>
  );
}
