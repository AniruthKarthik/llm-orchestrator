import * as Dialog from '@radix-ui/react-dialog';
import { useState, type FormEvent } from 'react';
import { ShieldAlert, X, Loader2 } from 'lucide-react';
import api from '@/api/client';
import { ErrorAlert } from '@/components/ui/primitives';
import { cn } from '@/lib/utils';
import {
  CAPABILITY_OPTIONS,
  MODEL_CONN_ID_PATTERN,
  MODEL_PROVIDERS,
  PRIVACY_TIERS,
  type ModelAccountType,
  type ModelCapabilities,
  type ModelConnection,
  type ModelConnectionInput,
  type ModelPrivacyTier,
  type ModelProvider,
} from '@/types/models';

const fieldClass =
  'h-9 w-full rounded-md border border-input bg-background px-3 text-xs text-foreground placeholder:text-muted-foreground focus:outline-none focus:border-primary focus:ring-2 focus:ring-primary/20 transition-colors disabled:opacity-60';
const labelClass = 'block font-mono text-[10px] font-medium uppercase tracking-[0.12em] text-muted-foreground mb-1';

interface ModelConnectionDialogProps {
  open: boolean;
  editing: ModelConnection | null;
  existingConnections: ModelConnection[];
  onOpenChange: (open: boolean) => void;
  onSaved: (conn: ModelConnection, isNew: boolean) => void;
}

export function ModelConnectionDialog({
  open,
  editing,
  existingConnections,
  onOpenChange,
  onSaved,
}: ModelConnectionDialogProps) {
  return (
    <Dialog.Root open={open} onOpenChange={onOpenChange}>
      <Dialog.Portal>
        <Dialog.Overlay className="fixed inset-0 z-[120] bg-black/45 backdrop-blur-[2px]" />
        <Dialog.Content className="fixed left-1/2 top-1/2 z-[121] w-[calc(100%-2rem)] max-w-2xl max-h-[90vh] -translate-x-1/2 -translate-y-1/2 rounded-md border border-border-strong bg-popover shadow-[var(--shadow-elevated)] flex flex-col overflow-hidden focus:outline-none">
          {open && (
            <ModelConnectionForm
              key={editing ? editing.id : 'new'}
              editing={editing}
              existingConnections={existingConnections}
              onClose={() => onOpenChange(false)}
              onSaved={onSaved}
            />
          )}
        </Dialog.Content>
      </Dialog.Portal>
    </Dialog.Root>
  );
}

function ModelConnectionForm({
  editing,
  existingConnections,
  onClose,
  onSaved,
}: {
  editing: ModelConnection | null;
  existingConnections: ModelConnection[];
  onClose: () => void;
  onSaved: (conn: ModelConnection, isNew: boolean) => void;
}) {
  const isEditing = editing !== null;

  const [id, setId] = useState(editing?.id ?? '');
  const [provider, setProvider] = useState<ModelProvider>(
    (editing?.provider as ModelProvider) || 'openai'
  );
  const [accountType, setAccountType] = useState<ModelAccountType>(
    editing
      ? ((editing.accountType as ModelAccountType) ||
          (editing.provider === 'local' ? 'local' : 'api_key'))
      : 'api_key'
  );
  const [privacy, setPrivacy] = useState<ModelPrivacyTier>(
    editing
      ? ((editing.privacy as ModelPrivacyTier) ||
          (editing.provider === 'local' ? 'local_only' : 'standard'))
      : 'standard'
  );
  const [endpoint, setEndpoint] = useState(editing?.endpoint ?? '');
  const [credentialId, setCredentialId] = useState(editing?.credentialId ?? '');
  const [modelsText, setModelsText] = useState((editing?.models ?? []).join(', '));
  const [capabilities, setCapabilities] = useState<ModelCapabilities>(
    editing ? { ...(editing.capabilities ?? {}) } : { tools: true }
  );
  const [allowedFallbacks, setAllowedFallbacks] = useState<string[]>(
    editing ? [...(editing.allowedFallbacks ?? [])] : []
  );
  const [maxLatencyMs, setMaxLatencyMs] = useState(
    editing?.maxLatencyMs ? String(editing.maxLatencyMs) : ''
  );
  const [costPer1kUsd, setCostPer1kUsd] = useState(
    editing?.costPer1kUsd ? String(editing.costPer1kUsd) : ''
  );
  const [rateLimitRps, setRateLimitRps] = useState(
    editing?.rateLimitRps ? String(editing.rateLimitRps) : ''
  );
  const [rateLimitBurst, setRateLimitBurst] = useState(
    editing?.rateLimitBurst ? String(editing.rateLimitBurst) : ''
  );
  const [enabled, setEnabled] = useState(editing ? editing.enabled : true);
  const [error, setError] = useState('');
  const [saving, setSaving] = useState(false);

  function handleProviderChange(next: ModelProvider) {
    setProvider(next);
    if (next === 'local') {
      if (accountType === 'enterprise_sso') setAccountType('local');
      setPrivacy('local_only');
      setCapabilities((prev) => ({ ...prev, local: true }));
    } else if (next === 'elevenlabs') {
      setAccountType('api_key');
      setPrivacy('standard');
      setCapabilities({ speechSynthesis: true });
    } else {
      if (accountType === 'local') setAccountType('api_key');
    }
  }

  function handlePrivacyChange(next: ModelPrivacyTier) {
    setPrivacy(next);
    if (next === 'local_only') {
      const localIDs = new Set(
        existingConnections.filter((c) => c.privacy === 'local_only').map((c) => c.id)
      );
      setAllowedFallbacks((prev) => prev.filter((fb) => localIDs.has(fb)));
    }
  }

  function toggleCapability(key: keyof ModelCapabilities) {
    if (provider === 'local' && key === 'local') return;
    if (provider === 'elevenlabs') return;
    setCapabilities((prev) => ({ ...prev, [key]: !prev[key] }));
  }

  function toggleFallback(connID: string) {
    setAllowedFallbacks((prev) =>
      prev.includes(connID) ? prev.filter((item) => item !== connID) : [...prev, connID]
    );
  }

  function parseOptionalNumber(raw: string, label: string, integer = false): number | undefined {
    const trimmed = raw.trim();
    if (!trimmed) return undefined;
    const value = Number(trimmed);
    if (!Number.isFinite(value) || value < 0 || (integer && !Number.isInteger(value))) {
      throw new Error(`${label} must be a non-negative ${integer ? 'whole number' : 'number'}.`);
    }
    return value;
  }

  async function handleSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    setError('');
    const trimmedID = id.trim();
    if (!MODEL_CONN_ID_PATTERN.test(trimmedID)) {
      setError('Connection ID must start with a letter or digit and contain only letters, digits, "_", ".", or "-".');
      return;
    }
    const trimmedEndpoint = endpoint.trim();
    if ((provider === 'local' || privacy === 'local_only') && !trimmedEndpoint) {
      setError('A local or local_only connection requires an endpoint URL (e.g. http://127.0.0.1:11434/v1).');
      return;
    }
    const trimmedCred = credentialId.trim();
    if (provider === 'elevenlabs' && !trimmedCred) {
      setError('An ElevenLabs connection requires a vault credential ID.');
      return;
    }
    if (/\s/.test(trimmedCred) || trimmedCred.startsWith('sk-')) {
      setError('Credential ID must reference a vault entry ID, not a raw API key.');
      return;
    }

    let payload: ModelConnectionInput;
    try {
      const models = modelsText
        .split(',')
        .map((m) => m.trim())
        .filter(Boolean);
      const parsedLatency = parseOptionalNumber(maxLatencyMs, 'Max latency (ms)', true);
      const parsedCost = parseOptionalNumber(costPer1kUsd, 'Cost per 1k USD');
      const parsedRps = parseOptionalNumber(rateLimitRps, 'Rate limit (RPS)');
      const parsedBurst = parseOptionalNumber(rateLimitBurst, 'Rate limit burst', true);

      const cleanCaps: ModelCapabilities = {};
      if (provider === 'elevenlabs') {
        cleanCaps.speechSynthesis = true;
      } else {
        for (const opt of CAPABILITY_OPTIONS) {
          if (capabilities[opt.key] || (provider === 'local' && opt.key === 'local')) {
            cleanCaps[opt.key] = true;
          }
        }
      }

      payload = {
        provider,
        accountType,
        privacy,
        capabilities: cleanCaps,
        enabled,
        ...(trimmedEndpoint ? { endpoint: trimmedEndpoint } : {}),
        ...(trimmedCred ? { credentialId: trimmedCred } : {}),
        ...(models.length > 0 ? { models } : {}),
        ...(allowedFallbacks.length > 0 ? { allowedFallbacks } : {}),
        ...(parsedLatency !== undefined ? { maxLatencyMs: parsedLatency } : {}),
        ...(parsedCost !== undefined ? { costPer1kUsd: parsedCost } : {}),
        ...(parsedRps !== undefined ? { rateLimitRps: parsedRps } : {}),
        ...(parsedBurst !== undefined ? { rateLimitBurst: parsedBurst } : {}),
      };
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Invalid connection configuration.');
      return;
    }

    setSaving(true);
    try {
      const { data } = await api.put<ModelConnection>(
        `/models/connections/${encodeURIComponent(trimmedID)}`,
        payload
      );
      onSaved(data, !isEditing);
      onClose();
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Failed to save model connection.');
    } finally {
      setSaving(false);
    }
  }

  const fallbackCandidates = existingConnections.filter((c) => c.id !== id.trim());
  const accountOptions: { value: ModelAccountType; label: string }[] =
    provider === 'local'
      ? [
          { value: 'local', label: 'local' },
          { value: 'api_key', label: 'api_key' },
        ]
      : provider === 'elevenlabs'
        ? [{ value: 'api_key', label: 'api_key' }]
        : [
            { value: 'api_key', label: 'api_key' },
            { value: 'enterprise_sso', label: 'enterprise_sso' },
          ];

  return (
    <>
      <div className="h-[3px] w-full bg-gradient-to-r from-primary via-gold to-primary shrink-0" />
      <div className="px-6 py-4 border-b border-border flex items-start justify-between gap-3 shrink-0">
        <div>
          <Dialog.Title className="font-display text-xl font-medium text-foreground leading-tight">
            {isEditing ? `Edit connection: ${editing.id}` : 'New model connection'}
          </Dialog.Title>
          <Dialog.Description className="text-xs text-muted-foreground mt-0.5">
            Configure a workspace-scoped provider route, privacy tier, vault credential ID, and fallback chain.
          </Dialog.Description>
        </div>
        <Dialog.Close
          aria-label="Close dialog"
          className="p-1 rounded-sm text-muted-foreground hover:text-foreground hover:bg-secondary transition-colors"
        >
          <X size={16} />
        </Dialog.Close>
      </div>

      <form onSubmit={handleSubmit} className="overflow-y-auto px-6 py-5 space-y-5">
        {error && <ErrorAlert message={error} />}

        <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
          <div>
            <label htmlFor="mc-id" className={labelClass}>Connection ID</label>
            <input
              id="mc-id"
              className={fieldClass}
              value={id}
              disabled={isEditing}
              onChange={(e) => setId(e.target.value)}
              placeholder="e.g. ollama-local or openai-prod"
              required
              maxLength={128}
            />
          </div>
          <div>
            <label htmlFor="mc-provider" className={labelClass}>Provider</label>
            <select
              id="mc-provider"
              className={fieldClass}
              value={provider}
              onChange={(e) => handleProviderChange(e.target.value as ModelProvider)}
            >
              {MODEL_PROVIDERS.map((p) => (
                <option key={p.value} value={p.value}>{p.label}</option>
              ))}
            </select>
          </div>
          <div>
            <label htmlFor="mc-account" className={labelClass}>Account Type</label>
            <select
              id="mc-account"
              className={fieldClass}
              value={accountType}
              onChange={(e) => setAccountType(e.target.value as ModelAccountType)}
            >
              {accountOptions.map((a) => (
                <option key={a.value} value={a.value}>{a.label}</option>
              ))}
            </select>
          </div>
          <div>
            <label htmlFor="mc-privacy" className={labelClass}>Privacy Tier</label>
            <select
              id="mc-privacy"
              className={fieldClass}
              value={privacy}
              disabled={provider === 'local' || provider === 'elevenlabs'}
              onChange={(e) => handlePrivacyChange(e.target.value as ModelPrivacyTier)}
            >
              {PRIVACY_TIERS.map((t) => (
                <option key={t.value} value={t.value}>{t.label} ({t.value})</option>
              ))}
            </select>
          </div>
        </div>

        {privacy === 'local_only' && (
          <div
            role="note"
            className="flex items-start gap-2.5 rounded-md border border-warning-border bg-warning-bg px-3.5 py-2.5 text-xs text-warning-text"
          >
            <ShieldAlert size={15} className="shrink-0 mt-0.5" />
            <span>
              <strong>local_only ceiling:</strong> endpoint must use a loopback or private address
              (e.g. <code>http://127.0.0.1:11434/v1</code>) and fallbacks are restricted to other{' '}
              <code>local_only</code> connections.
            </span>
          </div>
        )}

        {provider === 'elevenlabs' && (
          <div
            role="note"
            className="flex items-start gap-2.5 rounded-md border border-border-strong bg-secondary/40 px-3.5 py-2.5 text-xs text-muted-foreground"
          >
            <span>
              <strong>Speech synthesis only (MP3):</strong> requires <code>standard</code> privacy and
              a scoped vault credential. Excluded from text, planner, transcription, and{' '}
              <code>local_only</code> routes. Tasks must supply an explicit <code>voice</code> ID.
            </span>
          </div>
        )}

        <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
          <div>
            <label htmlFor="mc-endpoint" className={labelClass}>
              Endpoint URL {provider === 'local' || privacy === 'local_only' ? '(required)' : '(optional)'}
            </label>
            <input
              id="mc-endpoint"
              className={fieldClass}
              value={endpoint}
              onChange={(e) => setEndpoint(e.target.value)}
              placeholder={
                provider === 'local'
                  ? 'http://127.0.0.1:11434/v1'
                  : provider === 'elevenlabs'
                    ? 'https://api.elevenlabs.io/v1'
                    : 'https://api.openai.com/v1'
              }
            />
          </div>
          <div>
            <label htmlFor="mc-cred" className={labelClass}>
              Vault Credential ID {provider === 'elevenlabs' ? '(required)' : '(optional)'}
            </label>
            <input
              id="mc-cred"
              className={fieldClass}
              value={credentialId}
              onChange={(e) => setCredentialId(e.target.value)}
              placeholder={provider === 'elevenlabs' ? 'e.g. elevenlabs-speech-key' : 'e.g. openai-prod-key'}
            />
          </div>
        </div>

        <div>
          <label htmlFor="mc-models" className={labelClass}>Models (comma-separated, optional)</label>
          <input
            id="mc-models"
            className={fieldClass}
            value={modelsText}
            onChange={(e) => setModelsText(e.target.value)}
            placeholder={
              provider === 'local'
                ? 'llama3.2, qwen2.5-coder'
                : provider === 'elevenlabs'
                  ? 'eleven_multilingual_v2'
                  : 'gpt-4o-mini, gpt-4o'
            }
          />
        </div>

        <fieldset>
          <legend className={labelClass}>Capabilities</legend>
          <div className="grid grid-cols-2 sm:grid-cols-4 gap-2">
            {CAPABILITY_OPTIONS.map((opt) => {
              const locked =
                (provider === 'local' && opt.key === 'local') || provider === 'elevenlabs';
              const checked =
                provider === 'elevenlabs'
                  ? opt.key === 'speechSynthesis'
                  : locked || Boolean(capabilities[opt.key]);
              return (
                <label
                  key={opt.key}
                  className={cn(
                    'flex items-center gap-2 rounded-sm border border-border bg-secondary/40 px-2.5 py-1.5 text-xs text-foreground',
                    locked ? 'opacity-70 cursor-not-allowed' : 'cursor-pointer hover:bg-secondary'
                  )}
                >
                  <input
                    type="checkbox"
                    checked={checked}
                    disabled={locked}
                    onChange={() => toggleCapability(opt.key)}
                    className="accent-primary"
                  />
                  <span>{opt.label}</span>
                </label>
              );
            })}
          </div>
        </fieldset>

        {fallbackCandidates.length > 0 && (
          <fieldset>
            <legend className={labelClass}>Allowed Fallbacks</legend>
            <div className="grid grid-cols-1 sm:grid-cols-2 gap-2">
              {fallbackCandidates.map((cand) => {
                const blockedByPrivacy = privacy === 'local_only' && cand.privacy !== 'local_only';
                const checked = allowedFallbacks.includes(cand.id);
                return (
                  <label
                    key={cand.id}
                    className={cn(
                      'flex items-center justify-between gap-2 rounded-sm border border-border bg-secondary/40 px-2.5 py-1.5 text-xs',
                      blockedByPrivacy ? 'opacity-50 cursor-not-allowed' : 'cursor-pointer hover:bg-secondary'
                    )}
                  >
                    <span className="flex items-center gap-2 min-w-0">
                      <input
                        type="checkbox"
                        checked={checked}
                        disabled={blockedByPrivacy}
                        onChange={() => toggleFallback(cand.id)}
                        className="accent-primary"
                      />
                      <span className="font-mono truncate">{cand.id}</span>
                    </span>
                    <span className="font-mono text-[10px] text-muted-foreground shrink-0">
                      {cand.privacy}
                    </span>
                  </label>
                );
              })}
            </div>
          </fieldset>
        )}

        <div className="grid grid-cols-2 sm:grid-cols-4 gap-3">
          <div>
            <label htmlFor="mc-latency" className={labelClass}>Max Latency (ms)</label>
            <input
              id="mc-latency"
              type="number"
              min={0}
              step={1}
              className={fieldClass}
              value={maxLatencyMs}
              onChange={(e) => setMaxLatencyMs(e.target.value)}
              placeholder="0"
            />
          </div>
          <div>
            <label htmlFor="mc-cost" className={labelClass}>Cost / 1k USD</label>
            <input
              id="mc-cost"
              type="number"
              min={0}
              step="any"
              className={fieldClass}
              value={costPer1kUsd}
              onChange={(e) => setCostPer1kUsd(e.target.value)}
              placeholder="0.005"
            />
          </div>
          <div>
            <label htmlFor="mc-rps" className={labelClass}>Rate Limit (RPS)</label>
            <input
              id="mc-rps"
              type="number"
              min={0}
              step="any"
              className={fieldClass}
              value={rateLimitRps}
              onChange={(e) => setRateLimitRps(e.target.value)}
              placeholder="0"
            />
          </div>
          <div>
            <label htmlFor="mc-burst" className={labelClass}>Burst</label>
            <input
              id="mc-burst"
              type="number"
              min={0}
              step={1}
              className={fieldClass}
              value={rateLimitBurst}
              onChange={(e) => setRateLimitBurst(e.target.value)}
              placeholder="1"
            />
          </div>
        </div>

        <label className="flex items-center gap-2 text-xs text-foreground cursor-pointer">
          <input
            type="checkbox"
            checked={enabled}
            onChange={(e) => setEnabled(e.target.checked)}
            className="accent-primary"
          />
          <span>Enabled for routing</span>
        </label>

        <div className="flex justify-end gap-2 pt-4 border-t border-border">
          <Dialog.Close className="h-8 px-3.5 rounded-md border border-border-strong bg-card text-xs font-medium text-foreground hover:bg-secondary transition-colors">
            Cancel
          </Dialog.Close>
          <button
            type="submit"
            disabled={saving}
            className="h-8 px-3.5 rounded-md bg-primary text-primary-foreground text-xs font-medium hover:bg-primary-hover transition-colors disabled:opacity-50 inline-flex items-center gap-1.5"
          >
            {saving && <Loader2 size={13} className="animate-spin" />}
            {isEditing ? 'Save connection' : 'Create connection'}
          </button>
        </div>
      </form>
    </>
  );
}
