import assert from 'node:assert/strict';
import test from 'node:test';
import { makePublishedOutputPreview, publishedDownloadPath } from '../src/lib/publishedOutput.ts';

test('shows an approved report with its structured rows and preserves missing, zero, and false cells', () => {
  const preview = makePublishedOutputPreview({
    report: '# Weekly review',
    rows: [{ region: 'West', active: false, total: 0 }, { region: 'East', total: 8 }],
    response: 'Fallback',
  }, 'JSON', 'Outcome', false);
  assert.deepEqual(preview.text, { value: '# Weekly review', format: 'markdown', truncated: false });
  assert.deepEqual(preview.table, {
    columns: ['region', 'active', 'total'],
    rows: [['West', 'false', '0'], ['East', '', '8']],
    truncated: false,
  });
});

test('preserves legacy plain responses and interprets Markdown only in report contexts', () => {
  assert.deepEqual(makePublishedOutputPreview({ response: '# Plain' }, 'JSON', 'Output', false).text,
    { value: '# Plain', format: 'text', truncated: false });
  assert.equal(makePublishedOutputPreview({ output: '# Report' }, 'JSON', 'Output', true).text.format, 'markdown');
  assert.equal(makePublishedOutputPreview('# Report', 'MARKDOWN', 'Output', false).text.format, 'markdown');
  assert.equal(makePublishedOutputPreview({ unknown: 42 }, 'JSON', 'Output', false).text.value, '{\n  "unknown": 42\n}');
});

test('bounds row, column, cell, and free-text previews for oversized artifacts', () => {
  const records = Array.from({ length: 55 }, (_, index) => ({
    row: index,
    ...Object.fromEntries(Array.from({ length: 13 }, (_, column) => ['column-' + column, 'x'.repeat(400)])),
  }));
  const preview = makePublishedOutputPreview({ rows: records, report: 'R'.repeat(20_000) }, 'JSON', 'Output', true);
  assert.equal(preview.table.columns.length, 12);
  assert.equal(preview.table.rows.length, 50);
  assert.equal(preview.table.rows[49][0], '49');
  assert.ok(preview.table.rows[0][1].length <= 240);
  assert.ok(preview.table.truncated);
  assert.ok(preview.text.value.length <= 16_000);
  assert.ok(preview.text.truncated);
});

test('does not expand huge or deeply nested JSON just to produce a preview', () => {
  let nested = 'Hidden tail';
  for (let depth = 0; depth < 10_000; depth++) nested = { nested };
  const preview = makePublishedOutputPreview({ deep: nested, large: Array.from({ length: 5_000 }, () => 'A'.repeat(2_000)) }, 'JSON', 'Outcome', false);
  assert.equal(preview.text.format, 'json');
  assert.ok(preview.text.truncated);
  assert.ok(preview.text.value.length <= 16_000);
  assert.ok(!preview.text.value.includes('Hidden tail'));
});

test('derives token-bearing download paths from the selected run and authorized item', () => {
  assert.equal(publishedDownloadPath('sales', 'run-1', { kind: 'artifact', id: 'art-2', downloadUrl: 'https://elsewhere.test' }),
    '/api/v1/apps/sales/runs/run-1/artifacts/art-2');
  assert.equal(publishedDownloadPath('sales', 'run-1', { kind: 'file', id: 'file a', version: 3 }),
    '/api/v1/apps/sales/runs/run-1/files/file%20a/versions/3');
  for (const item of [
    { kind: 'artifact', id: '..' },
    { kind: 'artifact', id: '../another-run' },
    { kind: 'file', id: 'file', version: 0 },
    { kind: 'file', id: 'file', version: 1.5 },
  ]) {
    assert.equal(publishedDownloadPath('sales', 'run-1', item), null);
  }
});

test('preserves additional approved fields when a table or formatted report is present', () => {
  const preview = makePublishedOutputPreview({
    rows: [{ region: 'West' }],
    summary: 'This note belongs to the published output.',
  }, 'JSON', 'Outcome', false);
  assert.ok(preview.table);
  assert.deepEqual(JSON.parse(preview.details.value), { summary: 'This note belongs to the published output.' });
  const legacy = makePublishedOutputPreview({ response: 'same text', output: 'same text' }, 'JSON', 'Outcome', false);
  assert.equal(legacy.details, undefined);
});
