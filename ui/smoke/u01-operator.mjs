import assert from 'node:assert/strict';
import { execFileSync, spawn } from 'node:child_process';
import { randomBytes } from 'node:crypto';
import { once } from 'node:events';
import { access, mkdtemp, readFile, rm } from 'node:fs/promises';
import { createServer } from 'node:net';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { setTimeout as delay } from 'node:timers/promises';
import { fileURLToPath } from 'node:url';
import { chromium } from 'playwright-core';

const root = fileURLToPath(new URL('../../', import.meta.url));
const ownerKey = 'local-u01-smoke-administrator';
const vaultKey = randomBytes(32).toString('base64');

async function selectPort() {
  const listener = createServer();
  listener.listen(0, '127.0.0.1');
  await once(listener, 'listening');
  const { port } = listener.address();
  await new Promise((resolve, reject) => listener.close((error) => error ? reject(error) : resolve()));
  return port;
}

async function waitForServer(url, child) {
  const deadline = Date.now() + 10_000;
  do {
    if (child.exitCode !== null || child.signalCode !== null) break;
    const response = await fetch(url + '/api/v1/ready', { signal: AbortSignal.timeout(500) }).catch(() => null);
    if (response?.ok && (await response.json()).storageMode === 'memory') return;
    await delay(100);
  } while (Date.now() < deadline);
  throw new Error('U01 browser smoke server did not become ready in memory mode');
}

async function runU01(browser, base) {
  const ownerCtx = await browser.newContext({ acceptDownloads: true });
  const page = await ownerCtx.newPage();
  page.setDefaultTimeout(10_000);
  const errors = [];
  page.on('pageerror', (error) => errors.push(error.message));

  async function api(targetPage, path, { method = 'GET', data, status = 200 } = {}) {
    const headers = {};
    if (method !== 'GET') {
      const session = await targetPage.request.get(base + '/api/v1/session');
      const { authenticated, csrfToken } = await session.json();
      assert.equal(authenticated, true);
      headers['X-CSRF-Token'] = csrfToken;
      headers.Origin = base;
    }
    const response = await targetPage.request.fetch(base + '/api/v1' + path, { method, headers, data });
    assert.equal(response.status(), status, `${method} ${path}: ${await response.text()}`);
    if (status === 204) return null;
    return response.json();
  }

  // 1. Sign in as owner.
  await page.goto(base + '/config');
  await page.getByRole('heading', { name: 'Sign in to Orchestrator' }).waitFor();
  await page.getByLabel('API key').fill(ownerKey);
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await page.getByRole('heading', { name: 'Workspace settings' }).waitFor();

  // Seed one registered tool action and a reader member for later RBAC checks.
  await api(page, '/tools/sheets_read', {
    method: 'PUT',
    status: 200,
    data: {
      name: 'sheets_read',
      description: 'Read spreadsheet rows',
      method: 'GET',
      baseUrl: 'https://sheets.example.com',
      pathTemplate: '/v1/read',
      allowedHosts: ['sheets.example.com'],
    },
  });
  const reader = await api(page, '/members', {
    method: 'POST',
    status: 201,
    data: { id: 'reader-u01', role: 'reader', kind: 'user' },
  });

  // 2. Connect/register account without YAML/JSON.
  await page.getByPlaceholder('Connector ID (e.g. gws-ops)').fill('gws-ops');
  await page.getByPlaceholder('Account label (e.g. ops@company.com)').fill('ops@example.com');
  await page.getByPlaceholder('Authorization URL (HTTPS)').fill('https://accounts.example.com/auth');
  await page.getByPlaceholder('Token URL (HTTPS)').fill('https://oauth.example.com/token');
  await page.getByPlaceholder('OAuth Client ID').fill('client-u01');
  await page.getByPlaceholder('Scopes (comma or space separated)').fill('drive.readonly, gmail.send');
  await page.getByRole('button', { name: 'Register connector' }).click();
  await page.getByText('gws-ops', { exact: true }).waitFor();
  await page.getByRole('button', { name: 'Check' }).click();
  await page.getByText('PENDING', { exact: true }).waitFor();

  // Verify revocation recovery banner (real backend state) via Radix ConfirmDialog.
  await page.getByRole('button', { name: 'Revoke' }).click();
  await page.getByRole('button', { name: 'Revoke grant' }).click();
  await page.getByText('REVOKED', { exact: true }).waitFor();
  await page.getByText(/Grant revoked or credential missing\. Click Reconnect/).waitFor();

  // 3. Create & publish an agent with model and tools without YAML/JSON.
  await page.goto(base + '/agents');
  await page.getByRole('button', { name: 'Create agent' }).click();
  await page.getByPlaceholder('e.g. ops-analyst').fill('ops-analyst');
  await page.getByPlaceholder('e.g. Operations Analyst').fill('Ops Analyst');
  await page.getByLabel('Role').selectOption('RESEARCHER');
  await page.getByLabel('Provider').selectOption('browser-smoke');
  await page.getByLabel('Model').selectOption('local-echo');
  await page.getByLabel('System instructions').fill('Produce a crisp executive summary.');
  await page.getByLabel('sheets_read').check();
  await page.getByLabel('Add tool capability').fill('report_export');
  await page.getByRole('button', { name: 'Add tool' }).click();
  await page.getByRole('button', { name: 'Save & publish agent' }).click();
  await page.getByText('Agent "Ops Analyst" published as version 1.').waitFor();
  await page.getByText('Ops Analyst', { exact: true }).waitFor();
  await page.getByText('sheets_read', { exact: true }).waitFor();
  await page.getByText('report_export', { exact: true }).waitFor();

  // 4. Recovery on builder validation: empty name -> error; empty graph -> error; add node -> valid.
  await page.goto(base + '/workflows/new');
  await page.getByPlaceholder('Workflow Name').fill('   ');
  await page.getByRole('button', { name: 'Validate', exact: true }).click();
  await page.getByText('Workflow name is required.').waitFor();
  await page.getByPlaceholder('Workflow Name').fill('U01 Ops Flow');
  await page.getByRole('button', { name: 'Validate', exact: true }).click();
  await page.getByRole('status').getByText(/workflow has no tasks to execute/).waitFor();

  // Add task node and configure agent, prompt, approval, and structured options (zero JSON).
  await page.getByRole('button', { name: 'Add Task Node' }).click();
  await page.getByText('New Task', { exact: true }).first().click();
  await page.getByLabel('Agent (optional)').selectOption('ops-analyst');
  assert.equal(await page.getByLabel('Provider').inputValue(), 'browser-smoke');
  assert.equal(await page.getByLabel('Model').inputValue(), 'local-echo');
  await page.getByRole('button', { name: 'Prompt', exact: true }).click();
  await page.getByLabel('Task Prompt').fill('Weekly U01 report output');
  await page.getByRole('button', { name: 'Advanced', exact: true }).click();
  await page.getByLabel(/Require Approval/).check();
  await page.getByLabel('Failure Policy').selectOption('CONTINUE_ON_FAILURE');
  await page.getByLabel('Join Mode').selectOption('any');

  // Verify backend validation rejects join:"any" on a task with no dependencies, then recover.
  await page.getByRole('button', { name: 'Validate', exact: true }).click();
  await page.getByRole('status').getByText(/join.*any|dependencies/i).waitFor();
  await page.getByLabel('Join Mode').selectOption('all');

  // Validate valid graph before saving.
  await page.getByRole('button', { name: 'Validate', exact: true }).click();
  await page.getByText('Graph valid · 1 stage, 1 task').waitFor();

  // Save, execute, and follow the direct run link.
  await page.getByRole('button', { name: 'Save Workflow' }).click();
  await page.waitForURL(/\/workflows\/wf-/);
  const savedWfId = new URL(page.url()).pathname.split('/').pop();
  await page.getByRole('button', { name: 'Execute', exact: true }).click();
  await page.getByRole('link', { name: 'Open Run & Approvals →' }).click();
  await page.waitForURL(/\/executions\?run=/);
  await page.getByRole('button', { name: 'Approve', exact: true }).waitFor();
  await page.getByRole('button', { name: 'Approve', exact: true }).click();
  await page.getByRole('heading', { name: 'U01 Ops Flow · COMPLETED' }).waitFor();

  // 5. Download output artifact without YAML/JSON.
  await page.goto(base + '/artifacts');
  const [download] = await Promise.all([
    page.waitForEvent('download'),
    page.getByRole('button', { name: /^Download / }).first().click(),
  ]);
  assert.equal(await download.failure(), null);
  const downloadedPath = await download.path();
  const downloadedText = await readFile(downloadedPath, 'utf8');
  assert.ok(downloadedText.includes('Weekly U01 report output'), `Unexpected artifact download: ${downloadedText}`);

  // 6. Configure and test a trigger (dry-run fails without secret, passes with secret, fails on filter mismatch).
  await page.goto(base + '/config');
  await page.getByLabel('Trigger ID').fill('trg-u01');
  await page.getByLabel('Trigger name').fill('Lead Hook');
  await page.getByLabel('Trigger workflow').selectOption(savedWfId);
  await page.getByLabel('Trigger secret ref').fill('sec-trg-u01');
  await page.getByLabel('Trigger event filter').fill('lead.created');
  await page.getByRole('button', { name: 'Create trigger' }).click();
  await page.getByText('Lead Hook', { exact: true }).waitFor();

  await page.getByRole('button', { name: 'Test trigger trg-u01' }).click();
  await page.getByText('Trigger dry-run found issues').waitFor();

  await api(page, '/credentials/sec-trg-u01', {
    method: 'PUT',
    status: 204,
    data: {
      scope: { agentId: 'connector:trigger:trg-u01', provider: 'webhook', action: 'connector.client' },
      secret: 'u01-trigger-hmac-secret',
      expiresAt: new Date(Date.now() + 24 * 3600 * 1000).toISOString(),
    },
  });
  await page.getByLabel('Sample event type for trg-u01').fill('lead.created');
  await page.getByRole('button', { name: 'Test trigger trg-u01' }).click();
  await page.getByText('Trigger dry-run passed').waitFor();

  await page.getByLabel('Sample event type for trg-u01').fill('other.event');
  await page.getByRole('button', { name: 'Test trigger trg-u01' }).click();
  await page.getByText(/does not match filter/).waitFor();

  // 7. Expired grant alert + refresh recovery check (route-stubbed OAuth refresh response since no external OAuth IdP is configured).
  let refreshed = false;
  await page.route('**/api/v1/connectors', async (route) => {
    if (route.request().method() === 'GET') {
      await route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: JSON.stringify([{
          id: 'gws-expired',
          provider: 'google_workspace',
          grantType: 'team',
          authUrl: 'https://accounts.example.com/auth',
          tokenUrl: 'https://oauth.example.com/token',
          clientId: 'client-exp',
          requestedScopes: ['drive.readonly'],
          grantedScopes: ['drive.readonly'],
          status: refreshed ? 'CONNECTED' : 'EXPIRED',
          computedStatus: refreshed ? 'CONNECTED' : 'EXPIRED',
          hasRefreshToken: true,
        }]),
      });
    } else {
      await route.continue();
    }
  });
  await page.route('**/api/v1/connectors/gws-expired/refresh', async (route) => {
    refreshed = true;
    await route.fulfill({
      status: 200,
      contentType: 'application/json',
      body: JSON.stringify({
        id: 'gws-expired',
        provider: 'google_workspace',
        grantType: 'team',
        authUrl: 'https://accounts.example.com/auth',
        tokenUrl: 'https://oauth.example.com/token',
        clientId: 'client-exp',
        requestedScopes: ['drive.readonly'],
        grantedScopes: ['drive.readonly'],
        status: 'CONNECTED',
        computedStatus: 'CONNECTED',
        hasRefreshToken: true,
      }),
    });
  });
  await page.reload();
  await page.getByText('EXPIRED', { exact: true }).waitFor();
  await page.getByText(/Grant expired\. Click Refresh/).waitFor();
  await page.getByRole('button', { name: 'Refresh' }).click();
  await page.getByText('CONNECTED', { exact: true }).waitFor();

  // 8. Session expiration recovery.
  await ownerCtx.clearCookies();
  await page.goto(base + '/agents');
  await page.getByRole('heading', { name: 'Sign in to Orchestrator' }).waitFor();
  await page.getByLabel('API key').fill(ownerKey);
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await page.getByRole('heading', { name: 'Agent Registry' }).waitFor();

  // 9. Forbidden actions as reader role.
  const execRes = await api(page, '/workflows/' + encodeURIComponent(savedWfId) + '/execute', { method: 'POST', status: 202, data: {} });
  const readerCtx = await browser.newContext();
  const rPage = await readerCtx.newPage();
  rPage.setDefaultTimeout(10_000);
  rPage.on('pageerror', (error) => errors.push(error.message));

  await rPage.goto(base + '/agents');
  await rPage.getByLabel('API key').fill(reader.key);
  await rPage.getByRole('button', { name: 'Sign in', exact: true }).click();
  await rPage.getByText(/requires the builder or owner role/).waitFor();
  assert.equal(await rPage.getByRole('button', { name: 'Create agent' }).count(), 0);

  await rPage.goto(base + '/config');
  await rPage.getByText(/connecting, refreshing, or revoking accounts requires the operator or owner role/).waitFor();
  await rPage.getByText(/creating, testing, renewing, or deleting triggers requires the operator or owner role/).waitFor();

  await rPage.goto(base + '/executions?run=' + encodeURIComponent(execRes.runId));
  await rPage.getByText(/Your role \(reader\) is read-only for approvals/).waitFor();
  assert.equal(await rPage.getByRole('button', { name: 'Approve', exact: true }).count(), 0);
  await api(rPage, '/workflows/u01-wf/tasks/task-1/approve', { method: 'POST', status: 403, data: {} });

  await api(rPage, '/workflows/validate', { method: 'POST', status: 403, data: { name: 'x', tasks: [] } });
  await api(rPage, '/triggers/trg-u01/test', { method: 'POST', status: 403, data: {} });

  await readerCtx.close();
  await ownerCtx.close();
  assert.deepEqual(errors, []);
}

await access(join(root, 'ui', 'dist', 'index.html'));
const scratch = await mkdtemp(join(tmpdir(), 'orchestrator-u01-'));
let child;
let browser;
let log = '';
try {
  const binary = join(scratch, 'server.test');
  execFileSync('go', ['test', '-tags=browser_smoke', '-c', '-o', binary, './cmd/server'], {
    cwd: root,
    stdio: 'inherit',
  });
  const port = await selectPort();
  const base = 'http://127.0.0.1:' + port;
  child = spawn(binary, ['-test.run=^TestBrowserSmokeServer$', '-test.timeout=2m'], {
    cwd: root,
    env: {
      ...process.env,
      SERVER_HOST: '127.0.0.1',
      SERVER_PORT: String(port),
      DATABASE_URL: '',
      DEPLOYMENT_MODE: 'development',
      WORKSPACES_JSON: '',
      WORKFLOW_OVERLAP_JSON: '',
      VAULT_KEY: vaultKey,
      OIDC_ISSUER: '',
      OIDC_CLIENT_ID: '',
      OIDC_CLIENT_SECRET: '',
      API_KEY: ownerKey,
      WORKFLOW_TRIGGER_KEYS_JSON: '',
      GROQ_API_KEY: '',
      OPENAI_API_KEY: '',
      ANTHROPIC_API_KEY: '',
      GEMINI_API_KEY: '',
    },
  });
  child.stdout.on('data', (data) => { log += data; });
  child.stderr.on('data', (data) => { log += data; });
  await waitForServer(base, child);
  browser = await chromium.launch({ executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE });
  await runU01(browser, base);
  console.log('U01 operator browser suite passed: connect, revoke/expired recovery, agent publish, validate/build/execute/approve/download, trigger dry-run, session recovery, and reader RBAC rejections.');
} catch (error) {
  if (log) console.error(log.slice(-8_000));
  throw error;
} finally {
  await browser?.close();
  if (child && child.exitCode === null && child.signalCode === null) {
    const exited = once(child, 'exit');
    child.kill('SIGTERM');
    const [code, signal] = await exited;
    assert.equal(code, 0, 'U01 smoke server exit: ' + signal + '\n' + log.slice(-2_000));
  }
  await rm(scratch, { recursive: true, force: true });
}

