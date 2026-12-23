import assert from 'node:assert/strict';
import { execFileSync, spawn } from 'node:child_process';
import { once } from 'node:events';
import { access, mkdtemp, readFile, rm } from 'node:fs/promises';
import { createServer } from 'node:net';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { setTimeout as delay } from 'node:timers/promises';
import { fileURLToPath } from 'node:url';
import { chromium } from 'playwright-core';

const root = fileURLToPath(new URL('../../', import.meta.url));
const ownerKey = 'local-u03-smoke-administrator';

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
  throw new Error('U03 smoke server did not become ready in memory mode');
}

async function runU03(browser, base) {
  const ownerCtx = await browser.newContext();
  const page = await ownerCtx.newPage();
  page.setDefaultTimeout(10_000);
  const errors = [];
  page.on('pageerror', (e) => errors.push(e.message));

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

  // Sign in as owner and seed template + pinned instance.
  await page.goto(base + '/templates');
  await page.getByLabel('API key').fill(ownerKey);
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await page.getByRole('heading', { name: 'Reusable Templates' }).waitFor();

  await api(page, '/templates', {
    method: 'POST',
    status: 201,
    data: {
      id: 'weekly-brief-tpl',
      name: 'Weekly Brief Template',
      inputSchema: { topic: { type: 'string', required: true, description: 'Report topic' } },
      workflow: {
        name: 'Weekly Brief WF',
        tasks: [{
          id: 'summarize',
          name: 'Summarize',
          provider: 'browser-smoke',
          model: 'app-report',
          input: { prompt: JSON.stringify({
            report: '# Weekly forecast\n\n**Generated brief ready**\n\n- Revenue outlook\n- Expense outlook\n\n<img src="/artifact-preview-trap">\n[Blocked action](javascript:void(0))',
            summary: 'Additional approved review note',
            rows: Array.from({ length: 55 }, (_, index) => ({
              Region: index === 0 ? 'West' : 'Region ' + index,
              Total: index,
              ...(index === 0 ? {
                password: 'fixture-private-value',
                private_key: 'fixture-signer-value',
                internalNote: 'fixture-internal-value',
              } : {}),
            })),
          }) },
        }, {
          id: 'report-file',
          name: 'file.create',
          input: { name: 'weekly-brief.txt', mediaType: 'text/plain', content: 'Downloadable weekly brief' },
        }],
      },
    },
  });
  await api(page, '/templates/weekly-brief-tpl/versions/1/publish', { method: 'POST', status: 200 });
  await api(page, '/templates/weekly-brief-tpl/instantiate', {
    method: 'POST',
    status: 201,
    data: { workflowId: 'wf-brief-app', pinned: true },
  });

  // Reload /templates and publish a form app backed by the pinned instance via UI.
  await page.reload();
  await page.getByLabel('App slug').fill('weekly-brief');
  await page.getByLabel('App title').fill('Weekly Brief App');
  await page.getByLabel('Pinned template instance').selectOption({ index: 1 });
  await page.getByLabel('App view mode').selectOption('form');
  await page.getByLabel('Allowed outputs').fill('report, rows, summary, file');
  await page.getByLabel('Allow JSON artifact downloads').check();
  await page.getByLabel('Allow generated file downloads').check();
  await page.getByRole('button', { name: 'Publish app release' }).click();
  await page.getByText(/Save the access key for/i).waitFor();
  const appToken = (await page.locator('div.font-mono.break-all.select-all').innerText()).trim();
  assert.ok(appToken.startsWith('app_'), `Expected app_ token, got ${appToken}`);

  // Fresh unauthenticated browser context for end user (NO operator cookies!).
  const userCtx = await browser.newContext({ acceptDownloads: true });
  const uPage = await userCtx.newPage();
  uPage.setDefaultTimeout(10_000);
  uPage.on('pageerror', (e) => errors.push(e.message));

  await uPage.goto(base + '/apps/weekly-brief');
  await uPage.getByText('Open app: weekly-brief').waitFor();
  // Confirm NO operator sidebar / nav chrome is rendered!
  assert.equal(await uPage.getByText('LLM Orchestrator').count(), 0);
  assert.equal(await uPage.getByRole('link', { name: 'Settings' }).count(), 0);

  await uPage.getByLabel('App access key').fill(appToken);
  await uPage.getByRole('button', { name: 'Continue', exact: true }).click();
  await uPage.getByRole('heading', { name: 'Weekly Brief App' }).waitFor();
  await uPage.getByRole('textbox').fill('Q4 Growth');
  await uPage.getByRole('button', { name: 'Submit', exact: true }).click();
  await uPage.getByText('Run COMPLETED').waitFor();
  await uPage.getByRole('heading', { name: 'Weekly forecast' }).waitFor();
  await uPage.getByText('Generated brief ready', { exact: true }).waitFor();
  await uPage.getByRole('listitem').filter({ hasText: 'Revenue outlook' }).waitFor();
  const table = uPage.getByRole('table');
  assert.equal(await table.getByRole('columnheader').allTextContents().then((items) => items.join(', ')), 'Region, Total');
  assert.equal(await table.getByRole('cell', { name: 'West', exact: true }).count(), 1);
  assert.equal(await table.getByRole('row').count(), 51);
  await uPage.getByText('Preview truncated.', { exact: true }).waitFor();
  await uPage.getByText('More output', { exact: true }).click();
  await uPage.getByText('Additional approved review note').waitFor();
  await uPage.getByText('<img src="/artifact-preview-trap">', { exact: false }).first().waitFor();
  assert.equal(await uPage.locator('img[src="/artifact-preview-trap"]').count(), 0);
  assert.equal(await uPage.getByRole('link', { name: 'Blocked action' }).count(), 0);
  assert.ok(!(await uPage.locator('body').innerText()).includes('fixture-private-value'));

  // Download artifact from the scoped app view.
  const [download] = await Promise.all([
    uPage.waitForEvent('download'),
    uPage.getByRole('button', { name: 'Summarize' }).click(),
  ]);
  assert.equal(await download.failure(), null);
  const content = await readFile(await download.path(), 'utf8');
  const exported = JSON.parse(content);
  assert.ok(exported.report.includes('Generated brief ready'));
  assert.equal(exported.rows.length, 55);
  assert.deepEqual(exported.rows[0], { Region: 'West', Total: 0 });

  const [fileDownload] = await Promise.all([
    uPage.waitForEvent('download'),
    uPage.getByRole('button', { name: 'weekly-brief.txt', exact: true }).click(),
  ]);
  assert.equal(fileDownload.suggestedFilename(), 'weekly-brief.txt');
  assert.equal(await readFile(await fileDownload.path(), 'utf8'), 'Downloadable weekly brief');

  const appHeaders = { Authorization: 'Bearer ' + appToken };
  const runs = await uPage.request.get(base + '/api/v1/apps/weekly-brief/runs', { headers: appHeaders });
  assert.equal(runs.status(), 200);
  const [{ runId }] = await runs.json();
  const runResponse = await uPage.request.get(base + '/api/v1/apps/weekly-brief/runs/' + runId, { headers: appHeaders });
  assert.equal(runResponse.status(), 200);
  const { artifacts, files } = await runResponse.json();
  const secondRun = await uPage.request.post(base + '/api/v1/apps/weekly-brief/runs', {
    headers: appHeaders, data: { inputs: { topic: 'Next week' } },
  });
  assert.equal(secondRun.status(), 202);
  const { runId: secondRunId } = await secondRun.json();
  assert.notEqual(secondRunId, runId);
  const otherDetail = await uPage.request.get(base + '/api/v1/apps/weekly-brief/runs/' + secondRunId, { headers: appHeaders });
  assert.equal(otherDetail.status(), 200);

  for (const [item, status] of [[artifacts[0], 404], [files[0], 403]]) {
    const wrongRunUrl = item.downloadUrl.replace('/runs/' + runId + '/', '/runs/' + secondRunId + '/');
    const denied = await uPage.request.get(base + wrongRunUrl, { headers: appHeaders });
    assert.equal(denied.status(), status);
    assert.ok(!denied.headers()['content-disposition']);
  }

  // Verify app token is blocked from operator APIs and /api/v1/session.
  for (const opPath of ['/api/v1/workflows', '/api/v1/executions', '/api/v1/session']) {
    const r = await uPage.request.get(base + opPath, { headers: { Authorization: `Bearer ${appToken}` } });
    assert.equal(r.status(), 403, `Expected 403 for app token on ${opPath}, got ${r.status()}`);
  }

  // Owner revokes the app via Radix ConfirmDialog; end user loses access immediately.
  await page.getByRole('button', { name: 'Revoke' }).click();
  await page.getByRole('button', { name: 'Revoke app' }).click();
  await page.getByText(/Revoked app "weekly-brief"/).waitFor();
  await uPage.reload();
  await uPage.getByText('this app has been revoked').waitFor();

  await userCtx.close();
  await ownerCtx.close();
  assert.deepEqual(errors, []);
}

await access(join(root, 'ui', 'dist', 'index.html'));
const scratch = await mkdtemp(join(tmpdir(), 'orchestrator-u03-'));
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
  await runU03(browser, base);
  console.log('U03 published app browser suite passed: pinned template publish, standalone app shell, form run, bounded table and inert Markdown previews, filtered artifact and file downloads, wrong-run denial, and revocation.');
} catch (error) {
  if (log) console.error(log.slice(-8_000));
  throw error;
} finally {
  await browser?.close();
  if (child && child.exitCode === null && child.signalCode === null) {
    const exited = once(child, 'exit');
    child.kill('SIGTERM');
    const [code, signal] = await exited;
    assert.equal(code, 0, 'U03 smoke server exit: ' + signal + '\n' + log.slice(-2_000));
  }
  await rm(scratch, { recursive: true, force: true });
}

