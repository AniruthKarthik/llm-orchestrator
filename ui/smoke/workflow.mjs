import assert from 'node:assert/strict';
import { execFileSync, spawn } from 'node:child_process';
import { once } from 'node:events';
import { access, mkdtemp, rm } from 'node:fs/promises';
import { createServer } from 'node:net';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { setTimeout as delay } from 'node:timers/promises';
import { fileURLToPath } from 'node:url';
import { chromium } from 'playwright-core';

const root = fileURLToPath(new URL('../../', import.meta.url));
const key = 'local-browser-smoke-administrator';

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
  throw new Error('Browser smoke server did not become ready in memory mode');
}

async function runScenario(browser, base) {
  const page = await browser.newPage();
  page.setDefaultTimeout(10_000);
  const errors = [];
  page.on('pageerror', (error) => errors.push(error.message));

  await page.goto(base + '/workflows');
  await page.getByRole('heading', { name: 'Sign in to Orchestrator' }).waitFor();
  await page.getByLabel('API key').fill(key);
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await page.getByRole('heading', { name: 'Workflows', exact: true }).waitFor();

  async function api(path, { method = 'GET', data, status = 200 } = {}) {
    const headers = {};
    if (method !== 'GET') {
      const session = await page.request.get(base + '/api/v1/session');
      const { authenticated, csrfToken } = await session.json();
      assert.equal(authenticated, true);
      headers['X-CSRF-Token'] = csrfToken;
      headers.Origin = base;
    }
    const response = await page.request.fetch(base + '/api/v1' + path, { method, headers, data });
    assert.equal(response.status(), status, await response.text());
    return response.json();
  }

  for (const id of ['smoke-alpha', 'smoke-beta']) {
    await api('/workflows', {
      method: 'POST',
      status: 201,
      data: {
        id,
        name: id,
        tasks: [{
          id: 'shared-task',
          name: 'Shared task',
          provider: 'browser-smoke',
          model: 'local-echo',
          input: { prompt: 'result for ' + id },
          requiresApproval: true,
          timeoutMs: 60_000,
        }],
      },
    });
  }

  async function start(id) {
    await page.goto(base + '/workflows/' + id);
    await page.getByText('Shared task', { exact: true }).first().waitFor();
    const [response] = await Promise.all([
      page.waitForResponse((request) =>
        request.url() === base + '/api/v1/workflows/' + id + '/execute' &&
        request.request().method() === 'POST'),
      page.getByRole('button', { name: 'Execute', exact: true }).click(),
    ]);
    assert.equal(response.status(), 202, await response.text());
    const { runId } = await response.json();
    await page.goto(base + '/executions?run=' + encodeURIComponent(runId));
    await page.getByRole('button', { name: 'Approve', exact: true }).waitFor();
    await page.getByText('llm.generate', { exact: true }).waitFor();
    await page.getByText('provider:browser-smoke/local-echo', { exact: true }).waitFor();
    return runId;
  }

  const alpha = await start('smoke-alpha');
  await page.getByText('LIVE STREAM', { exact: true }).waitFor();
  const reconnect = page.waitForEvent('websocket', (socket) => socket.url().endsWith('/api/v1/ws'));
  await page.reload();
  const socket = await reconnect;
  await page.getByText('LIVE STREAM', { exact: true }).waitFor();
  await Promise.all([
    socket.waitForEvent('framereceived', ({ payload }) => {
      const event = JSON.parse(payload.toString());
      return event.runId === alpha && event.type === 'TASK_COMPLETED';
    }),
    page.getByRole('button', { name: 'Approve', exact: true }).click(),
  ]);
  await page.getByRole('heading', { name: 'smoke-alpha · COMPLETED' }).waitFor();
  await page.getByText(/Approval approved · by owner/).waitFor();

  const beta = await start('smoke-beta');
  await page.getByRole('button', { name: 'Approve', exact: true }).click();
  await page.getByRole('heading', { name: 'smoke-beta · COMPLETED' }).waitFor();
  const rejected = await start('smoke-beta');
  await page.getByRole('button', { name: 'Reject', exact: true }).click();
  await page.getByRole('heading', { name: 'smoke-beta · FAILED' }).waitFor();
  await page.getByRole('button', { name: /Token Usage/ }).click();
  await page.getByText('Totals from recorded executions', { exact: true }).waitFor();

  const transactionWait = await api('/executions/' + alpha + '/events');
  assert.ok(transactionWait.some((event) => event.type === 'TASK_WAITING_FOR_APPROVAL'));
  assert.ok(transactionWait.some((event) => event.type === 'TASK_COMPLETED'));
  for (const [runId, workflowId] of [[alpha, 'smoke-alpha'], [beta, 'smoke-beta']]) {
    const artifacts = await api('/artifacts?' + new URLSearchParams({ runId, taskId: 'shared-task' }));
    assert.equal(artifacts.length, 1);
    assert.equal(artifacts[0].workflowId, workflowId);
    assert.equal(artifacts[0].data.response, 'result for ' + workflowId);
  }
  assert.deepEqual(await api('/artifacts?runId=' + rejected), []);
  await page.goto(base + '/config');
  await page.getByLabel('Member ID').fill('reviewer');
  await page.getByRole('button', { name: 'Issue key' }).click();
  await page.getByText('Save the key for reviewer now.', { exact: false }).waitFor();
  await page.getByRole('button', { name: 'Dismiss key' }).click();
  await page.getByLabel('Role for reviewer').selectOption('approver');
  await page.waitForFunction(() => document.querySelector('[aria-label="Role for reviewer"]')?.value === 'approver');
  page.once('dialog', dialog => dialog.accept());
  await page.getByRole('button', { name: 'Revoke' }).click();
  await page.getByLabel('Role for reviewer').waitFor({ state: 'detached' });
  await page.goto(base + '/artifacts');
  await page.getByLabel('Upload a file').setInputFiles({ name: 'smoke.csv', mimeType: 'text/csv', buffer: Buffer.from('name,value\nexample,1\n') });
  await page.getByRole('link', { name: 'smoke.csv', exact: true }).waitFor();
  const [download] = await Promise.all([
    page.waitForEvent('download'),
    page.getByRole('link', { name: 'smoke.csv', exact: true }).click(),
  ]);
  assert.equal(download.suggestedFilename(), 'smoke.csv');
  assert.equal(await download.failure(), null);
  assert.deepEqual(errors, []);
}

await access(join(root, 'ui', 'dist', 'index.html'));
const scratch = await mkdtemp(join(tmpdir(), 'orchestrator-browser-'));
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
      VAULT_KEY: '',
      OIDC_ISSUER: '',
      OIDC_CLIENT_ID: '',
      OIDC_CLIENT_SECRET: '',
      API_KEY: key,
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
  await runScenario(browser, base);
  console.log('Browser smoke passed for login, membership management, run submission, reconnect, approval, rejection, usage, run-scoped artifacts and file upload/download.');
} catch (error) {
  if (log) console.error(log.slice(-8_000));
  throw error;
} finally {
  await browser?.close();
  if (child && child.exitCode === null && child.signalCode === null) {
    const exited = once(child, 'exit');
    child.kill('SIGTERM');
    const [code, signal] = await exited;
    assert.equal(code, 0, 'Smoke server exit: ' + signal + '\n' + log.slice(-2_000));
  }
  await rm(scratch, { recursive: true, force: true });
}
