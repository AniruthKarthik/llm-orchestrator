export type ModelProvider = 'openai' | 'anthropic' | 'gemini' | 'groq' | 'local' | 'elevenlabs';
export type ModelAccountType = 'api_key' | 'enterprise_sso' | 'local';
export type ModelPrivacyTier = 'standard' | 'enterprise_zero_retention' | 'local_only';
export type ModelRoutingPrefer = '' | 'cost' | 'latency' | 'privacy';

export interface ModelCapabilities {
  tools?: boolean;
  vision?: boolean;
  streaming?: boolean;
  json?: boolean;
  local?: boolean;
  imageGeneration?: boolean;
  audioTranscription?: boolean;
  speechSynthesis?: boolean;
}

export interface ModelConnection {
  id: string;
  provider: string;
  accountType: string;
  endpoint?: string;
  credentialId?: string;
  privacy: string;
  models?: string[];
  capabilities?: ModelCapabilities;
  maxLatencyMs?: number;
  costPer1kUsd?: number;
  rateLimitRps?: number;
  rateLimitBurst?: number;
  allowedFallbacks?: string[];
  entitlementStatus: string;
  entitlementMessage?: string;
  enabled: boolean;
  createdAt?: string;
  updatedAt?: string;
}

export interface ModelConnectionInput {
  provider: ModelProvider;
  accountType: ModelAccountType;
  endpoint?: string;
  credentialId?: string;
  privacy: ModelPrivacyTier;
  models?: string[];
  capabilities: ModelCapabilities;
  maxLatencyMs?: number;
  costPer1kUsd?: number;
  rateLimitRps?: number;
  rateLimitBurst?: number;
  allowedFallbacks?: string[];
  enabled: boolean;
}

export interface ModelRoutingPolicy {
  connectionId?: string;
  requiredCapabilities?: string[];
  privacy?: string;
  maxLatencyMs?: number;
  maxCostPer1kUsd?: number;
  prefer?: ModelRoutingPrefer;
  allowFallback?: boolean;
}

export interface RouteRejection {
  connectionId: string;
  reason: string;
}

export interface RouteDecision {
  selected: string;
  chain: ModelConnection[];
  rejected?: RouteRejection[];
}

export const MODEL_PROVIDERS: { value: ModelProvider; label: string }[] = [
  { value: 'openai', label: 'OpenAI' },
  { value: 'anthropic', label: 'Anthropic' },
  { value: 'gemini', label: 'Gemini' },
  { value: 'groq', label: 'Groq' },
  { value: 'local', label: 'Local (Ollama / OpenAI-compatible)' },
  { value: 'elevenlabs', label: 'ElevenLabs (Speech synthesis only)' },
];

export const PRIVACY_TIERS: { value: ModelPrivacyTier; label: string; hint: string }[] = [
  { value: 'standard', label: 'Standard', hint: 'Cloud API with standard retention' },
  {
    value: 'enterprise_zero_retention',
    label: 'Enterprise zero retention',
    hint: 'Cloud API contracted for zero data retention',
  },
  {
    value: 'local_only',
    label: 'Local only',
    hint: 'Loopback or private network host only; blocks cloud fallbacks',
  },
];

export const CAPABILITY_OPTIONS: { key: keyof ModelCapabilities; label: string; routeKey: string }[] = [
  { key: 'tools', label: 'Tools', routeKey: 'tools' },
  { key: 'vision', label: 'Vision', routeKey: 'vision' },
  { key: 'streaming', label: 'Streaming', routeKey: 'streaming' },
  { key: 'json', label: 'JSON', routeKey: 'json' },
  { key: 'local', label: 'Local', routeKey: 'local' },
  { key: 'imageGeneration', label: 'Image gen', routeKey: 'image_generation' },
  { key: 'audioTranscription', label: 'Transcription', routeKey: 'audio_transcription' },
  { key: 'speechSynthesis', label: 'Speech', routeKey: 'speech_synthesis' },
];

export const MODEL_CONN_ID_PATTERN = /^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$/;

export function privacyBadgeLabel(privacy: string): string {
  switch (privacy) {
    case 'local_only':
      return 'local_only';
    case 'enterprise_zero_retention':
      return 'zero-retention';
    case 'standard':
      return 'standard';
    default:
      return privacy || 'unknown';
  }
}

export function privacyBadgeTone(privacy: string): 'info' | 'warning' | 'neutral' {
  switch (privacy) {
    case 'local_only':
      return 'info';
    case 'enterprise_zero_retention':
      return 'warning';
    default:
      return 'neutral';
  }
}
