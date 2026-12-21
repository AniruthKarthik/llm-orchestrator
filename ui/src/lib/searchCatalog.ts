export interface EnvVarEntry {
  name: string;
  section: 'Database' | 'Server & Auth' | 'LLM Providers' | 'Cost & CLI';
  defaultValue?: string;
  description: string;
  keywords: string[];
}

export interface HelpTopic {
  id: string;
  title: string;
  summary: string;
  keywords: string[];
  steps?: string[];
  notes?: string[];
  cta?: { label: string; to: string };
}

export const ENV_VARS: EnvVarEntry[] = [
  // Database
  { name: 'WORKSPACE_ID', section: 'Database', defaultValue: 'default', description: 'Unique workspace identifier mapped to a dedicated PostgreSQL database or schema.', keywords: ['env', 'database', 'tenant', 'workspace', 'schema'] },
  { name: 'WORKSPACES_JSON', section: 'Database', description: 'Optional shared-hosting manifest (max 100 workspaces) with per-tenant origin, apiKey, databaseUrl, and vaultKey.', keywords: ['env', 'multi-tenant', 'shared', 'manifest', 'workspaces', 'config'] },
  { name: 'DATABASE_URL', section: 'Database', description: 'PostgreSQL connection string. Leave empty to run with volatile in-memory storage (resets on restart).', keywords: ['env', 'postgres', 'db', 'storage', 'persistence', 'memory'] },
  { name: 'ALLOW_MEMORY_FALLBACK', section: 'Database', defaultValue: 'false', description: 'When true, falls back to in-memory storage if PostgreSQL startup fails. Must be false in production.', keywords: ['env', 'database', 'fallback', 'memory', 'postgres'] },
  { name: 'MIGRATIONS_PATH', section: 'Database', defaultValue: 'migrations', description: 'Directory path containing PostgreSQL schema migration SQL files.', keywords: ['env', 'sql', 'migrate', 'schema'] },

  // Server & Auth
  { name: 'DEPLOYMENT_MODE', section: 'Server & Auth', defaultValue: 'development', description: 'Set to production to enforce 32+ char API_KEY, HTTPS ALLOWED_ORIGIN, PostgreSQL, and disabled Compose editing.', keywords: ['env', 'prod', 'production', 'development', 'mode', 'security'] },
  { name: 'SERVER_PORT', section: 'Server & Auth', defaultValue: ':8080', description: 'HTTP listen port for the orchestrator server.', keywords: ['env', 'port', 'listen', 'http', 'address'] },
  { name: 'SERVER_HOST', section: 'Server & Auth', defaultValue: '127.0.0.1', description: 'Bind address. Local binaries default to loopback; containers bind separately.', keywords: ['env', 'host', 'bind', 'loopback', 'network'] },
  { name: 'LOG_LEVEL', section: 'Server & Auth', defaultValue: 'info', description: 'Structured log verbosity: info (default) or debug.', keywords: ['env', 'logs', 'debug', 'verbose', 'observability'] },
  { name: 'ALLOWED_ORIGIN', section: 'Server & Auth', defaultValue: '*', description: 'Allowed CORS and WebSocket origin. Production requires a single HTTPS origin.', keywords: ['env', 'cors', 'origin', 'websocket', 'https', 'security'] },
  { name: 'API_KEY', section: 'Server & Auth', description: 'Enables authentication for REST, WebSocket, and browser sessions (X-API-Key or Bearer token). Required in production.', keywords: ['env', 'auth', 'key', 'secret', 'login', 'session', 'token', 'security'] },
  { name: 'OIDC_ISSUER', section: 'Server & Auth', description: 'OpenID Connect issuer URL for built-in SSO sign-in. Discovery must be reachable at boot.', keywords: ['env', 'sso', 'oidc', 'login', 'identity', 'auth'] },
  { name: 'OIDC_CLIENT_ID', section: 'Server & Auth', description: 'OAuth/OIDC client ID registered with your identity provider.', keywords: ['env', 'sso', 'oidc', 'client', 'auth'] },
  { name: 'OIDC_CLIENT_SECRET', section: 'Server & Auth', description: 'OAuth/OIDC client secret stored outside version control.', keywords: ['env', 'sso', 'oidc', 'secret', 'auth'] },
  { name: 'WORKFLOW_OVERLAP_JSON', section: 'Server & Auth', description: 'Optional JSON map of workflow IDs to "queue" or "reject" (default) when concurrent runs overlap.', keywords: ['env', 'overlap', 'queue', 'concurrency', 'workflow'] },
  { name: 'WORKFLOW_TRIGGER_KEYS_JSON', section: 'Server & Auth', description: 'Optional JSON map of approved workflow IDs to distinct CI/trigger credentials (requires API_KEY).', keywords: ['env', 'trigger', 'ci', 'webhook', 'credentials', 'json'] },
  { name: 'ENABLE_COMPOSE_EDITING', section: 'Server & Auth', defaultValue: 'false', description: 'Opt-in flag to allow editing docker-compose.yaml from Settings. Requires API_KEY; disabled in production.', keywords: ['env', 'docker', 'compose', 'yaml', 'settings', 'infrastructure'] },
  { name: 'VAULT_KEY', section: 'Server & Auth', description: 'Base64-encoded 32 random bytes for encrypting stored connector/provider credentials. Requires API_KEY.', keywords: ['env', 'vault', 'encrypt', 'secret', 'connector', 'security'] },

  // LLM Providers
  { name: 'GROQ_API_KEY', section: 'LLM Providers', description: 'API key for Groq hosted inference models.', keywords: ['env', 'provider', 'llm', 'groq', 'key', 'model'] },
  { name: 'OPENAI_API_KEY', section: 'LLM Providers', description: 'API key for OpenAI text, vision, image generation, transcription, and speech models.', keywords: ['env', 'provider', 'llm', 'openai', 'gpt', 'whisper', 'tts', 'image'] },
  { name: 'ANTHROPIC_API_KEY', section: 'LLM Providers', description: 'API key for Anthropic Claude models.', keywords: ['env', 'provider', 'llm', 'anthropic', 'claude', 'key'] },
  { name: 'GEMINI_API_KEY', section: 'LLM Providers', description: 'API key for Google Gemini models.', keywords: ['env', 'provider', 'llm', 'gemini', 'google', 'key'] },

  // Cost & CLI
  { name: 'MODEL_PRICING_JSON', section: 'Cost & CLI', description: 'Optional JSON object defining USD-per-million-token input/output rates (and image/audio costs) for budget tracking.', keywords: ['env', 'cost', 'pricing', 'budget', 'usd', 'tokens', 'billing'] },
  { name: 'ORCH_API_URL', section: 'Cost & CLI', defaultValue: 'http://127.0.0.1:8080/api/v1', description: 'Optional API base URL used by the orch CLI for trace and replay commands.', keywords: ['env', 'cli', 'orch', 'url', 'replay', 'trace'] },
];

export const HELP_TOPICS: HelpTopic[] = [
  {
    id: 'overview',
    title: 'Getting Started',
    summary: 'Overview of the control room, workflows, agents, and live execution stream.',
    keywords: ['help', 'start', 'guide', 'overview', 'intro', 'how', 'dashboard'],
    steps: [
      'Configure at least one LLM provider key (e.g., OPENAI_API_KEY, GROQ_API_KEY, ANTHROPIC_API_KEY, or GEMINI_API_KEY) and restart the server.',
      'Open Workflows → New Workflow to draft a DAG, validate its graph, save it, and run it.',
      'Monitor live events, approve gated actions, and inspect run traces in Executions.',
    ],
    notes: [
      'Press ⌘K / Ctrl+K from any screen to jump to pages, actions, agents, workflows, ENV variables, or help topics.',
      'Comma-separate multiple terms in search (for example: "agent, env") to inspect multiple categories at once.',
    ],
    cta: { label: 'Create a workflow', to: '/workflows/new' },
  },
  {
    id: 'edges',
    title: 'DAG Builder & Edges',
    summary: 'How to add nodes, connect tasks, drop edges anywhere on a node, and delete individual edges.',
    keywords: ['help', 'builder', 'dag', 'edge', 'connect', 'delete', 'node', 'arrow', 'port', 'workflow'],
    steps: [
      'Click "Add Task Node" or click the + button inside any node card to spawn a connected child task.',
      'To connect two existing nodes, drag from a node’s right (output) square port and drop anywhere inside the destination node’s rectangle — it automatically connects to the left (input) port.',
      'To remove a single edge, click the edge line (it highlights in antique brass) and press Delete or Backspace.',
      'Always click Validate and Save Workflow before clicking Execute.',
    ],
    notes: [
      'Connections are strict and cycle-free: duplicate edges and cycles are blocked automatically.',
      'Deleting an edge leaves both nodes intact.',
    ],
    cta: { label: 'Open workflow builder', to: '/workflows/new' },
  },
  {
    id: 'agents',
    title: 'Agents & Tool Configuration',
    summary: 'Create, edit, configure, and publish versioned specialist agents with models, prompts, and tools.',
    keywords: ['help', 'add agent', 'create agent', 'configure agent', 'agent', 'tools', 'prompt', 'role', 'publish', 'catalog'],
    steps: [
      'Go to Agents (or search "Add an agent" in ⌘K) and click "Create agent".',
      'Assign an ID, display name, role (EXECUTOR, RESEARCHER, PLANNER, REVIEWER, EVALUATOR), provider, and model.',
      'Add a system prompt, choose allowed tools/capabilities, and optionally attach a vault credential scope.',
      'Click "Save & publish agent" — builder or owner role is required.',
    ],
    notes: [
      'You can click the edit icon on any existing agent card to publish a new version.',
    ],
    cta: { label: 'Open Agent Registry', to: '/agents?new=1' },
  },
  {
    id: 'approvals',
    title: 'Approvals & Uncertain Actions',
    summary: 'Review gated side effects, approve or reject pending runs, and resolve uncertain external effects.',
    keywords: ['help', 'approval', 'approve', 'reject', 'uncertain', 'effect', 'execution', 'monitor', 'review', 'trace'],
    steps: [
      'Tasks marked "Require Approval" pause execution and surface as an Action Required ticket in Executions.',
      'Inspect the destination, credential scope, parameter digest, and payload preview before deciding.',
      'Add an optional decision note and click Approve or Reject (requires approver or owner role).',
      'If an external side effect ends in UNCERTAIN status, verify the target system and mark it applied or not applied.',
    ],
    cta: { label: 'Open Execution Monitor', to: '/executions' },
  },
  {
    id: 'env',
    title: 'Configuration & ENV',
    summary: 'Reference of server, database, auth, provider, vault, and pricing environment variables.',
    keywords: ['help', 'env', 'environment', 'config', 'configuration', 'settings', 'database', 'api_key', 'vault', 'pricing', 'postgres'],
    notes: [
      'Copy .env.example to .env for local development. Never commit .env or secrets.',
      'Set DATABASE_URL to persist workflows, runs, and files across restarts; otherwise the server runs in memory mode.',
      'Production requires DEPLOYMENT_MODE=production, 32+ char API_KEY, HTTPS ALLOWED_ORIGIN, PostgreSQL, and disabled Compose editing.',
    ],
    cta: { label: 'Open Workspace Settings', to: '/config' },
  },
  {
    id: 'templates',
    title: 'Templates & Published Apps',
    summary: 'Package workflows into reusable templates and publish standalone end-user apps.',
    keywords: ['help', 'template', 'publish', 'app', 'slug', 'token', 'package', 'reusable'],
    steps: [
      'Open a saved workflow in the builder and click "Package as Template" to create a credential-free snapshot.',
      'Instantiate the template in Templates with your workspace connector bindings.',
      'Publish an app release pinned to that template instance (form, chat, or report view) with zero operator chrome.',
    ],
    cta: { label: 'Open Templates & Apps', to: '/templates' },
  },
  {
    id: 'rbac',
    title: 'Members, Connectors & Security',
    summary: 'Manage workspace members, RBAC roles, OAuth connector grants, triggers, and schedules.',
    keywords: ['help', 'rbac', 'member', 'role', 'owner', 'builder', 'operator', 'approver', 'reader', 'oauth', 'connector', 'webhook', 'trigger', 'schedule', 'security'],
    steps: [
      'Owners manage API keys, member roles, and SSO bindings under Settings → Members & RBAC.',
      'Operators and owners connect OAuth accounts under Settings → Connected Accounts & Consent.',
      'Configure cron schedules, signed webhook triggers, scoped knowledge corpora, and voice session consent in Settings.',
    ],
    cta: { label: 'Open Settings', to: '/config#settings-members' },
  },
  {
    id: 'shortcuts',
    title: 'Keyboard Shortcuts',
    summary: 'Navigate, search, and edit workflows quickly from the keyboard.',
    keywords: ['help', 'keyboard', 'shortcut', 'hotkey', 'cmd', 'ctrl', 'delete', 'escape'],
  },
];

export const KEYBOARD_SHORTCUTS = [
  { keys: '⌘K / Ctrl+K', action: 'Open global search & command palette' },
  { keys: '?', action: 'Open Help & ENV reference guide' },
  { keys: '↑ / ↓', action: 'Navigate search results' },
  { keys: 'Enter', action: 'Open or execute highlighted search result' },
  { keys: 'Tab', action: 'Cycle category filters inside search palette' },
  { keys: 'Delete / Backspace', action: 'Delete selected edge or node in the workflow builder' },
  { keys: 'Esc', action: 'Close search palette or help modal' },
];

export interface SearchableItem {
  id: string;
  label: string;
  description?: string;
  group: 'Actions' | 'Pages' | 'Live' | 'Config & ENV' | 'Help';
  keywords?: string[];
  badge?: string;
}

/**
 * Multi-item & multi-token scoring search.
 * Supports comma-separated queries (e.g. "agent, env") to surface matches from multiple intents at once.
 */
export function rankSearchItems<T extends SearchableItem>(items: T[], rawQuery: string): T[] {
  const trimmed = rawQuery.trim().toLowerCase();
  if (!trimmed) return items;

  const clauses = trimmed
    .split(',')
    .map((c) => c.trim())
    .filter(Boolean);

  if (clauses.length === 0) return items;

  const scored: Array<{ item: T; score: number }> = [];
  for (const item of items) {
    const label = item.label.toLowerCase();
    const desc = (item.description ?? '').toLowerCase();
    const group = item.group.toLowerCase();
    const badge = (item.badge ?? '').toLowerCase();
    const kw = (item.keywords ?? []).join(' ').toLowerCase();
    const haystack = `${label} ${desc} ${group} ${badge} ${kw}`;

    let bestScore = -1;
    for (const clause of clauses) {
      const tokens = clause.split(/\s+/).filter(Boolean);
      if (tokens.length === 0) continue;
      if (!tokens.every((tok) => haystack.includes(tok))) continue;

      let score = 10;
      if (label === clause) score += 100;
      else if (label.startsWith(clause)) score += 60;
      else if (label.includes(clause)) score += 35;

      for (const tok of tokens) {
        if (label.startsWith(tok)) score += 22;
        else if (label.includes(tok)) score += 12;
        else if (kw.includes(tok)) score += 8;
        else if (desc.includes(tok)) score += 5;
        else if (group.includes(tok) || badge.includes(tok)) score += 3;
      }

      if (score > bestScore) bestScore = score;
    }

    if (bestScore >= 0) {
      scored.push({ item, score: bestScore });
    }
  }

  return scored.sort((a, b) => b.score - a.score).map((entry) => entry.item);
}

