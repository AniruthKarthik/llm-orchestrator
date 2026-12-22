import assert from 'node:assert/strict';
import { execFileSync, spawn } from 'node:child_process';
import { randomBytes } from 'node:crypto';
import { once } from 'node:events';
import { mkdtemp, rm } from 'node:fs/promises';
import { createServer } from 'node:net';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { setTimeout as delay } from 'node:timers/promises';
import { fileURLToPath } from 'node:url';
import { chromium } from 'playwright-core';

const root = fileURLToPath(new URL('../../', import.meta.url));
const ownerKey = 'local-alignment-smoke-admin';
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
  throw new Error('Alignment smoke server did not become ready');
}

async function api(page, base, path, { method = 'GET', data, status = 200 } = {}) {
  const headers = {};
  if (method !== 'GET') {
    const session = await page.request.get(base + '/api/v1/session');
    const { authenticated, csrfToken } = await session.json();
    assert.equal(authenticated, true);
    headers['X-CSRF-Token'] = csrfToken;
    headers.Origin = base;
  }
  const response = await page.request.fetch(base + '/api/v1' + path, { method, headers, data });
  assert.equal(response.status(), status, `${method} ${path}: ${await response.text()}`);
  if (status === 204) return null;
  return response.json();
}

async function runChecks(browser, base) {
  const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 } });
  const page = await ctx.newPage();
  page.setDefaultTimeout(10_000);
  const pageErrors = [];
  page.on('pageerror', (err) => pageErrors.push(err.message));

  // Sign in as owner
  await page.goto(base + '/');
  await page.getByLabel('API key').fill(ownerKey);
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await page.getByRole('heading', { name: 'Overview' }).waitFor();

  // Seed named agent, 2-node DAG workflow, reader member, and 51 extra workflows
  const agentVer = await api(page, base, '/catalog/agents', {
    method: 'POST',
    status: 201,
    data: {
      id: 'audit-agent',
      name: 'Audit Agent',
      role: 'EXECUTOR',
      provider: 'browser-smoke',
      model: 'local-echo',
      systemPrompt: 'Agent owned prompt',
    },
  });
  await api(page, base, `/catalog/agents/audit-agent/versions/${agentVer.version}/publish`, {
    method: 'POST',
    status: 200,
    data: {},
  });
  const wf = await api(page, base, '/workflows', {
    method: 'POST',
    status: 201,
    data: {
      name: 'Alpha Flow',
      description: 'Two node DAG for alignment test',
      tasks: [
        { id: 'step-a', name: 'Step A', dependencies: [], provider: 'browser-smoke', model: 'local-echo', input: { prompt: 'hi' } },
        { id: 'step-b', name: 'Step B', dependencies: ['step-a'], agentId: 'audit-agent', input: { prompt: 'finish' } },
      ],
    },
  });
  const exec = await api(page, base, `/workflows/${encodeURIComponent(wf.id)}/execute`, { method: 'POST', status: 202, data: {} });
  assert.ok(exec.runId);

  const reader = await api(page, base, '/members', {
    method: 'POST',
    status: 201,
    data: { id: 'align-reader', role: 'reader', kind: 'user' },
  });

  // 1. UI-11: Unknown operator route shows Page not found
  await page.goto(base + '/this-route-does-not-exist');
  await page.getByRole('heading', { name: 'Page not found' }).waitFor();
  await page.getByRole('link', { name: 'Go to Dashboard' }).waitFor();
  await page.getByRole('link', { name: 'Browse Workflows' }).waitFor();
  console.log('✓ UI-11 404 route');

  // 2. UI-14: Command palette focus restoration
  await page.goto(base + '/');
  await page.getByRole('heading', { name: 'Overview' }).waitFor();
  const searchBtn = page.getByRole('button', { name: /Search pages, workflows, ENV/i });
  await searchBtn.focus();
  await searchBtn.click();
  await page.getByRole('dialog', { name: 'Global search' }).waitFor();
  await page.keyboard.press('Escape');
  await page.getByRole('dialog', { name: 'Global search' }).waitFor({ state: 'hidden' });
  await delay(50);
  const activeTag = await page.evaluate(() => document.activeElement?.textContent ?? '');
  assert.match(activeTag, /Search pages/i, 'Focus should return to masthead search trigger');
  console.log('✓ UI-14 focus restoration');

  // 3. UI-17: Dashboard metrics 503 shows unavailable instead of false 0
  let failMetrics = true;
  await page.route('**/api/v1/metrics', async (route) => {
    if (failMetrics) {
      await route.fulfill({ status: 503, contentType: 'application/json', body: JSON.stringify({ error: 'metrics down' }) });
      return;
    }
    await route.continue();
  });
  await page.goto(base + '/');
  await page.getByText('Metrics unavailable').waitFor();
  const retryMetricsBtn = page.getByRole('button', { name: /Retry/i });
  await retryMetricsBtn.waitFor();
  failMetrics = false;
  await retryMetricsBtn.click({ timeout: 3000 }).catch(() => {});
  await page.getByText('Metrics unavailable').waitFor({ state: 'hidden' });
  await page.unroute('**/api/v1/metrics');
  console.log('✓ UI-17 metrics 503 recovery');

  // 4. UI-01: Dirty navigation guard on empty renamed draft & saved workflow
  await page.goto(base + '/workflows/new');
  const titleInput = page.getByLabel('Workflow name');
  await titleInput.fill('Renamed Empty Draft');
  await page.getByRole('button', { name: 'Back to workflows' }).click();
  await page.getByRole('heading', { name: 'Unsaved changes' }).waitFor();
  await page.getByRole('button', { name: 'Stay', exact: true }).click();
  assert.equal(await titleInput.inputValue(), 'Renamed Empty Draft');
  await page.getByRole('button', { name: 'Back to workflows' }).click();
  await page.getByRole('button', { name: 'Discard', exact: true }).click();
  await page.waitForURL(/\/workflows$/);

  // Also verify SPA browser Back button triggers router-level useBlocker dirty guard (UI-01)
  await page.goto(base + '/workflows');
  await page.getByRole('heading', { name: 'Workflows' }).waitFor();
  await page.getByRole('button', { name: 'New Workflow' }).click();
  await page.waitForURL(/\/workflows\/new$/);
  await page.getByLabel('Workflow name').fill('Back Guard Draft');
  await page.goBack();
  await page.getByRole('heading', { name: 'Unsaved changes' }).waitFor();
  await page.getByRole('button', { name: 'Discard', exact: true }).click();
  await page.waitForURL(/\/workflows$/);
  console.log('✓ UI-01 dirty navigation guard (including browser Back)');

  // 5. UI-02 & UI-03: Named-agent precedence + inspector rename & edge delete Undo
  await page.goto(base + '/workflows/' + wf.id);
  await page.getByText('Step B', { exact: true }).first().click();
  assert.equal(await page.getByLabel('Provider').isDisabled(), true, 'Provider must be disabled when named agent is bound');
  assert.equal(await page.getByLabel('Model').isDisabled(), true, 'Model must be disabled when named agent is bound');
  await page.getByRole('button', { name: 'Use task provider/model' }).click();
  assert.equal(await page.getByLabel('Provider').isDisabled(), false, 'Provider must become editable after switching to custom mode');
  const undoBtn = page.getByRole('button', { name: 'Undo', exact: true });
  assert.equal(await undoBtn.isDisabled(), false);
  await undoBtn.click();
  await page.getByText('Step B', { exact: true }).first().click();
  assert.equal(await page.getByLabel('Provider').isDisabled(), true, 'Undo restores named-agent binding');

  // Verify bound agent node displays saved agent model instead of "No model" (UI-02)
  const stepBNode = page.locator('.react-flow__node[data-id="step-b"]');
  const stepBText = await stepBNode.textContent();
  assert.ok(!stepBText?.includes('No model'), `Bound agent node showed false "No model": ${stepBText}`);
  assert.ok(stepBText?.includes('local-echo'), `Bound agent node missing effective model: ${stepBText}`);

  // Inspector rename on blur pushes history
  const taskNameInput = page.getByLabel('Task Name');
  await taskNameInput.focus();
  await taskNameInput.fill('Step B Renamed');
  await taskNameInput.blur();
  assert.equal(await undoBtn.isDisabled(), false);
  await undoBtn.click();
  await page.getByText('Step B', { exact: true }).first().waitFor();

  // Keyboard edge Delete pushes history & Undo restores edge (UI-03)
  await page.locator('.react-flow__edge').first().click({ force: true });
  await page.keyboard.press('Delete');
  assert.equal(await page.locator('.react-flow__edge').count(), 0, 'Edge should be deleted via keyboard');
  assert.equal(await undoBtn.isDisabled(), false, 'Undo must be enabled after keyboard edge delete');
  await undoBtn.click();
  assert.equal(await page.locator('.react-flow__edge').count(), 1, 'Undo must restore deleted edge');
  console.log('✓ UI-02 named-agent precedence & UI-03 history (incl. keyboard edge delete)');

  // 6. UI-04 & UI-05: Run-scoped trace toggle, pause+filter, effects 503, and approvals 503 recovery
  let failEffectsOnce = true;
  await page.route('**/api/v1/effects?runId=*', async (route) => {
    if (failEffectsOnce) {
      failEffectsOnce = false;
      await route.fulfill({ status: 503, contentType: 'application/json', body: JSON.stringify({ error: 'effects timeout' }) });
      return;
    }
    await route.continue();
  });
  let failApprovalsOnce = true;
  await page.route('**/api/v1/approvals', async (route) => {
    if (failApprovalsOnce) {
      failApprovalsOnce = false;
      await route.fulfill({ status: 503, contentType: 'application/json', body: JSON.stringify({ error: 'approvals unavailable' }) });
      return;
    }
    await route.continue();
  });
  await page.goto(base + `/executions?run=${encodeURIComponent(exec.runId)}`);
  await page.getByText('Alpha Flow').waitFor();
  await page.getByText('Side-effect ledger unavailable').waitFor();
  await page.getByText('Approval feed temporarily unavailable').waitFor();
  // Healthy approval poll within 2s clears stale outage banner automatically
  await page.getByText('Approval feed temporarily unavailable').waitFor({ state: 'hidden', timeout: 6000 });
  await page.getByRole('button', { name: 'This run', exact: true }).waitFor();
  await page.getByRole('button', { name: 'Workspace live', exact: true }).waitFor();
  await page.getByRole('button', { name: 'Pause', exact: true }).click();
  await page.getByLabel('Filter events').fill('__no_such_event__');
  await page.getByText('No events match your current filter.').waitFor();
  await page.unroute('**/api/v1/effects?runId=*');
  await page.unroute('**/api/v1/approvals');
  console.log('✓ UI-04 run-scoped trace/pause & UI-05 independent effects/approvals 503 recovery');

  // 7. UI-06: PublishedAppPage aborts cleanly to recoverable error state
  const appCtx = await browser.newContext();
  const appPage = await appCtx.newPage();
  appPage.setDefaultTimeout(10_000);
  await appPage.route('**/api/v1/apps/broken-slug', (route) => route.abort('failed'));
  await appPage.addInitScript(() => sessionStorage.setItem('orch_app_token:broken-slug', 'app_test_key'));
  await appPage.goto(base + '/apps/broken-slug');
  await appPage.getByRole('heading', { name: 'Unable to open broken-slug' }).waitFor();
  await appPage.getByRole('button', { name: 'Retry', exact: true }).waitFor();
  await appPage.getByRole('button', { name: 'Change key', exact: true }).waitFor();
  await appCtx.close();
  console.log('✓ UI-06 published app recoverable network failure');

  // 8. UI-08: imap_smtp connector shows mailDestinations enrollment UI
  await api(page, base, '/connectors', {
    method: 'POST',
    status: 201,
    data: {
      id: 'mail-ops',
      provider: 'imap_smtp',
      grantType: 'team',
      authUrl: 'https://auth.example.com/authorize',
      tokenUrl: 'https://auth.example.com/token',
      clientId: 'client-123',
      requestedScopes: ['mail.read'],
    },
  });
  await page.goto(base + '/config#settings-connectors');
  await page.getByText('Re-enroll required').waitFor();
  await page.getByPlaceholder('imaps://imap.example.com:993').first().waitFor();
  console.log('✓ UI-08 mailbox endpoint enrollment UI');

  // 9. UI-21: Knowledge requiresReindex badge
  await page.route('**/api/v1/knowledge/documents', (route) => route.fulfill({
    status: 200,
    contentType: 'application/json',
    body: JSON.stringify([{
      id: 'legacy-doc',
      sourceType: 'manual',
      sourceId: 'old-note',
      title: 'Legacy Note',
      revision: '1',
      status: 'ACTIVE',
      requiresReindex: true,
      updatedAt: new Date().toISOString(),
    }]),
  }));
  await page.reload();
  await page.getByText('Re-index required').waitFor();
  await page.unroute('**/api/v1/knowledge/documents');
  console.log('✓ UI-21 knowledge requiresReindex badge');

  // 10. UI-07 & UI-19: 52+ workflows — "On this page:" label & page-2 global search hit
  for (let i = 1; i <= 52; i += 1) {
    const padded = String(i).padStart(3, '0');
    await api(page, base, '/workflows', {
      method: 'POST',
      status: 201,
      data: { name: `Zeta Catalog Item ${padded}`, tasks: [] },
    });
  }
  await page.goto(base + '/workflows');
  await page.getByText('53 total').waitFor();
  await page.getByRole('button', { name: /COMPLETED/ }).click();
  await page.getByText('Alpha Flow').waitFor();
  await page.getByText('1 total').waitFor();
  await page.getByRole('button', { name: /ALL/ }).click();
  await page.getByRole('button', { name: 'Search pages, workflows, ENV' }).click();
  const paletteInput = page.getByRole('dialog', { name: 'Global search' }).locator('input');
  await paletteInput.fill('Zeta Catalog Item 052');
  await page.getByRole('dialog', { name: 'Global search' }).getByText('Zeta Catalog Item 052').waitFor();
  await page.keyboard.press('Escape');
  console.log('✓ UI-07 cross-page status filter & total, UI-19 server-backed global search');

  // 11. UI-10: Reader RBAC hides create workflow and guards /workflows/new
  const rCtx = await browser.newContext();
  const rPage = await rCtx.newPage();
  await rPage.goto(base + '/workflows');
  await rPage.getByLabel('API key').fill(reader.key);
  await rPage.getByRole('button', { name: 'Sign in', exact: true }).click();
  await rPage.getByRole('heading', { name: 'Workflows' }).waitFor();
  assert.equal(await rPage.getByRole('button', { name: /New Workflow/i }).count(), 0);
  await rPage.goto(base + '/workflows/new');
  await rPage.getByText(/does not have permission to create or edit workflows/i).waitFor();
  await rCtx.close();
  console.log('✓ UI-10 reader RBAC affordances');

  // 12. UI-12 & UI-13: 320px/390px/768px/1440px Fit View bounds, plan collapsed, zero masthead overlap/overflow
  for (const vp of [
    { width: 320, height: 700 },
    { width: 390, height: 844 },
    { width: 768, height: 1024 },
    { width: 1440, height: 900 },
  ]) {
    await page.setViewportSize(vp);
    await page.goto(base + '/workflows/' + wf.id);
    await page.locator('.react-flow__node[data-id="step-a"]').waitFor();
    await delay(250);
    const bounds = await page.evaluate(() => {
      const canvas = document.querySelector('.drafting-canvas')?.getBoundingClientRect();
      const nodes = Array.from(document.querySelectorAll('.react-flow__node')).map((el) => {
        const r = el.getBoundingClientRect();
        return { id: el.getAttribute('data-id'), left: r.left, right: r.right, top: r.top, bottom: r.bottom };
      });
      return { canvas: canvas ? { left: canvas.left, right: canvas.right, top: canvas.top, bottom: canvas.bottom } : null, nodes };
    });
    assert.ok(bounds.canvas, `Canvas missing at ${vp.width}`);
    for (const n of bounds.nodes) {
      assert.ok(
        n.left >= bounds.canvas.left - 4 && n.right <= bounds.canvas.right + 4,
        `Node ${n.id} clipped horizontally at ${vp.width}px: ${JSON.stringify(n)} vs canvas ${JSON.stringify(bounds.canvas)}`,
      );
    }
    if (vp.width <= 390) {
      await page.getByRole('button', { name: 'Plan', exact: true }).waitFor();
      await page.goto(base + '/workflows');
      await page.getByRole('heading', { name: 'Workflows' }).waitFor();
      const wfOverflow = await page.evaluate(() => {
        const main = document.querySelector('main');
        return main ? main.scrollWidth - main.clientWidth : 0;
      });
      assert.ok(wfOverflow <= 1, `Workflows main overflowed at ${vp.width}px by ${wfOverflow}px`);
      const mastheadOverlap = await page.evaluate(() => {
        const brand = document.querySelector('header a[aria-label="LLM Orchestrator home"]')?.getBoundingClientRect();
        const search = document.querySelector('header button[aria-label="Open global search"]')?.getBoundingClientRect();
        if (!brand || !search) return false;
        return brand.right > search.left + 1;
      });
      assert.equal(mastheadOverlap, false, `Brand overlapped utility search button at ${vp.width}px`);
    }
  }
  console.log('✓ UI-12 Fit View node bounds (320/390/768/1440) & UI-13 mobile masthead/overflow');

  // 13. UI-20: file.create typed input round-trip preserving unknown extension keys
  await page.setViewportSize({ width: 1440, height: 900 });
  const fileWf = await api(page, base, '/workflows', {
    method: 'POST',
    status: 201,
    data: {
      name: 'File Create Roundtrip',
      tasks: [
        {
          id: 'mk-file',
          name: 'file.create',
          dependencies: [],
          input: { name: 'initial.txt', mediaType: 'text/plain', content: 'v1', customMeta: 'keep-me' },
        },
      ],
    },
  });
  await page.goto(base + '/workflows/' + fileWf.id);
  await page.locator('.react-flow__node[data-id="mk-file"]').click();
  const fileNameInput = page.getByLabel('File name');
  assert.equal(await fileNameInput.inputValue(), 'initial.txt');
  await fileNameInput.fill('updated.txt');
  await fileNameInput.blur();
  await page.getByRole('button', { name: 'Save Workflow' }).click();
  await page.getByText('Workflow changes saved.').waitFor();
  const reloadedFileWf = await api(page, base, '/workflows/' + fileWf.id);
  assert.equal(reloadedFileWf.tasks['mk-file'].input.name, 'updated.txt');
  assert.equal(reloadedFileWf.tasks['mk-file'].input.customMeta, 'keep-me');
  console.log('✓ UI-20 file.create typed input lossless round-trip');

  // 14. UI-24: Server-backed Sign out clears HttpOnly session cookie
  await page.getByRole('button', { name: 'Sign out' }).click();
  await page.getByRole('heading', { name: 'Sign in to Orchestrator' }).waitFor();
  await page.reload();
  await page.getByRole('heading', { name: 'Sign in to Orchestrator' }).waitFor();
  console.log('✓ UI-24 server-backed sign out');

  assert.deepEqual(pageErrors, [], `Unexpected page errors: ${pageErrors.join('; ')}`);
  await ctx.close();
}

const temp = await mkdtemp(join(tmpdir(), 'orch-alignment-smoke-'));
const binary = join(temp, 'server.test');
const port = await selectPort();
const base = `http://127.0.0.1:${port}`;
let child;

try {
  execFileSync('go', ['test', '-tags=browser_smoke', '-c', '-o', binary, './cmd/server'], { cwd: root, stdio: 'inherit' });
  child = spawn(binary, ['-test.run=^TestBrowserSmokeServer$', '-test.timeout=2m'], {
    cwd: root,
    stdio: 'ignore',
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
  await waitForServer(base, child);
  const browser = await chromium.launch({ headless: true });
  try {
    await runChecks(browser, base);
  } finally {
    await browser.close();
  }
  console.log('ALL ALIGNMENT CHECKS PASSED');
} finally {
  if (child && child.exitCode === null && child.signalCode === null) {
    child.kill('SIGTERM');
    await Promise.race([once(child, 'exit'), delay(3_000)]);
    if (child.exitCode === null && child.signalCode === null) child.kill('SIGKILL');
  }
  await rm(temp, { recursive: true, force: true });
}

