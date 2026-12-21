import assert from 'node:assert/strict';
import test from 'node:test';
import { artifactFilename } from '../src/lib/downloadArtifact.ts';

test('sanitizes artifact names and infers extensions without raw JSON leakage', () => {
  assert.equal(
    artifactFilename({
      id: 'a1', workflowId: 'w', taskId: 't', name: 'Weekly Report / Q4', type: 'TEXT',
      data: { response: 'All good' }, createdAt: '',
    }),
    'Weekly-Report-Q4.txt'
  );
  assert.equal(
    artifactFilename({
      id: 'a2', workflowId: 'w', taskId: 't', name: 'leads', type: 'CSV',
      data: 'name,email\na,a@b.com\n', createdAt: '',
    }),
    'leads.csv'
  );
  assert.equal(
    artifactFilename({
      id: 'a3', workflowId: 'w', taskId: 't', name: 'metrics', type: 'JSON',
      data: { total: 42 }, createdAt: '',
    }),
    'metrics.json'
  );
  assert.equal(
    artifactFilename({
      id: 'a4', workflowId: 'w', taskId: 't', name: 'summary.md', type: 'MARKDOWN',
      data: '# Summary', createdAt: '',
    }),
    'summary.md'
  );
});

