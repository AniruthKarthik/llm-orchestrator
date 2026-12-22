import assert from 'node:assert/strict';
import { execFileSync, spawn } from 'node:child_process';
import { randomBytes } from 'node:crypto';
import { once } from 'node:events';
import { access, mkdtemp, rm } from 'node:fs/promises';
import { createServer as createHTTPServer } from 'node:http';
import { createServer } from 'node:net';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { setTimeout as delay } from 'node:timers/promises';
import { fileURLToPath } from 'node:url';
import { chromium } from 'playwright-core';

const root = fileURLToPath(new URL('../../', import.meta.url));
const ownerKey = 'local-providers-smoke-administrator';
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
  throw new Error('Providers browser smoke server did not become ready in memory mode');
}

async function startMockLocalModelServer() {
  const server = createHTTPServer((req, res) => {
    if (req.url === '/v1/models' || req.url === '/models') {
      res.writeHead(200, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify({ data: [{ id: 'llama3.2' }, { id: 'qwen2.5-coder' }] }));
      return;
    }
    res.writeHead(404);
    res.end();
  });
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  const { port } = server.address();
  return {
    url: `http://127.0.0.1:${port}/v1`,
    close: () => new Promise((resolve, reject) => server.close((err) => (err ? reject(err) : resolve()))),
  };
}

async function runProvidersSmoke(browser, base, localModelURL) {
  const ownerCtx = await browser.newContext();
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
    const response = await targetPage.request.fetch(base + '/api' + '/v1' + path, { method, headers, data });
    assert.equal(response.status(), status, `${method} ${path}: ${await response.text()}`);
    if (status === 204) return null;
    return response.json();
  }

  // 1. Sign in as owner and navigate to /providers.
  await page.goto(base + '/providers');
  await page.getByRole('heading', { name: 'Sign in to Orchestrator' }).waitFor();
  await page.getByLabel('API key').fill(ownerKey);
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await page.getByRole('heading', { name: 'AI Infrastructure Providers' }).waitFor();

  const reader = await api(page, '/members', {
    method: 'POST',
    status: 201,
    data: { id: 'reader-providers', role: 'reader', kind: 'user' },
  });

  // 2. Create a local_only connection.
  await page.getByRole('button', { name: 'New connection' }).click();
  await page.getByLabel('Connection ID').fill('ollama-local');
  await page.getByLabel('Provider').selectOption('local');
  await page.getByText(/local_only ceiling:/i).waitFor();
  await page.getByLabel(/Endpoint URL/i).fill(localModelURL);
  await page.getByLabel('Models (comma-separated, optional)').fill('llama3.2');
  await page.getByRole('button', { name: 'Create connection' }).click();
  await page.getByText('ollama-local', { exact: true }).first().waitFor();
  await page.getByText('Local/private host only · no cloud fallback').waitFor();

  // 3. Create a standard cloud connection.
  await page.getByRole('button', { name: 'New connection' }).click();
  await page.getByLabel('Connection ID').fill('openai-cloud');
  await page.getByLabel('Provider').selectOption('openai');
  await page.getByLabel(/Endpoint URL/i).fill('https://api.openai.com/v1');
  await page.getByLabel('Cost / 1k USD').fill('0.005');
  await page.getByRole('button', { name: 'Create connection' }).click();
  await page.getByText('openai-cloud', { exact: true }).first().waitFor();

  // 4. Edit local_only connection: confirm cloud fallback is disabled, update models, save.
  const localCard = page.locator('div.bg-card', { hasText: 'ollama-local' }).first();
  await localCard.getByRole('button', { name: 'Edit' }).click();
  const cloudFallbackCheckbox = page.locator('label', { hasText: 'openai-cloud' }).locator('input[type="checkbox"]');
  assert.equal(await cloudFallbackCheckbox.isDisabled(), true, 'local_only must disable non-local_only fallback');
  await page.getByLabel('Models (comma-separated, optional)').fill('llama3.2, qwen2.5-coder');
  await page.getByRole('button', { name: 'Save connection' }).click();
  await localCard.getByText('qwen2.5-coder').waitFor();

  // 5. Verify local_only connection against mock local /v1/models endpoint.
  await localCard.getByRole('button', { name: 'Verify' }).click();
  await localCard.getByText('VERIFIED', { exact: true }).waitFor();

  // 6. Test routing preview with local_only ceiling.
  await page.getByLabel('Privacy Ceiling').selectOption('local_only');
  await page.getByRole('button', { name: 'Preview route' }).click();
  await page.getByText('Selected', { exact: true }).waitFor();
  await page.getByText(/Rejected Candidates/).waitFor();
  await page.locator('li', { hasText: 'openai-cloud' }).waitFor();

  // 7. Delete cloud connection via ConfirmDialog.
  const cloudCard = page.locator('div.bg-card', { hasText: 'openai-cloud' }).first();
  await cloudCard.getByRole('button', { name: 'Delete' }).click();
  await page.getByRole('button', { name: 'Delete connection' }).click();
  await page.getByRole('heading', { name: 'Delete model connection?' }).waitFor({ state: 'hidden' });
  await cloudCard.waitFor({ state: 'hidden' });

  assert.deepEqual(errors, []);
  await ownerCtx.close();

  // 8. Reader RBAC: read-only notice, no mutating buttons, routing preview still available.
  const readerCtx = await browser.newContext();
  const readerPage = await readerCtx.newPage();
  readerPage.setDefaultTimeout(10_000);
  const readerErrors = [];
  readerPage.on('pageerror', (error) => readerErrors.push(error.message));

  await readerPage.goto(base + '/providers');
  await readerPage.getByRole('heading', { name: 'Sign in to Orchestrator' }).waitFor();
  await readerPage.getByLabel('API key').fill(reader.key);
  await readerPage.getByRole('button', { name: 'Sign in', exact: true }).click();
  await readerPage.getByText(/Read-only view: creating, editing, verifying, or deleting/i).waitFor();
  assert.equal(await readerPage.getByRole('button', { name: 'New connection' }).count(), 0);
  assert.equal(await readerPage.getByRole('button', { name: 'Edit' }).count(), 0);
  assert.equal(await readerPage.getByRole('button', { name: 'Verify' }).count(), 0);
  assert.equal(await readerPage.getByRole('button', { name: 'Delete' }).count(), 0);

  await readerPage.getByRole('button', { name: 'Preview route' }).click();
  await readerPage.getByText('Selected', { exact: true }).waitFor();
  assert.deepEqual(readerErrors, []);
  await readerCtx.close();
}

await access(join(root, 'ui', 'dist', 'index.html'));
const scratch = await mkdtemp(join(tmpdir(), 'orchestrator-providers-'));
const mockLocal = await startMockLocalModelServer();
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
  await runProvidersSmoke(browser, base, mockLocal.url);
  console.log('Providers browser smoke suite passed: create, local_only fallback guard, edit, verify, route preview, delete, and reader read-only view.');
} catch (error) {
  if (log) console.error(log.slice(-8_000));
  throw error;
} finally {
  await browser?.close();
  if (child && child.exitCode === null && child.signalCode === null) {
    const exited = once(child, 'exit');
    child.kill('SIGTERM');
    const [code, signal] = await exited;
    assert.equal(code, 0, 'Providers smoke server exit: ' + signal + '\n' + log.slice(-2_000));
  }
  await mockLocal.close();
  await rm(scratch, { recursive: true, force: true });
}
