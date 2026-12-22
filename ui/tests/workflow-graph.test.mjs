import test from 'node:test';
import assert from 'node:assert/strict';
import {
  canConnect,
  computeAutoLayout,
  normalizeGraphSnapshot,
  workflowPayload,
} from '../src/lib/workflowGraph.ts';

test('canConnect rejects self, duplicate, and cycle edges', () => {
  const edges = [
    { source: 'a', target: 'b' },
    { source: 'b', target: 'c' },
  ];
  assert.equal(canConnect('a', 'a', edges), false);
  assert.equal(canConnect('a', 'b', edges), false);
  assert.equal(canConnect('c', 'a', edges), false);
  assert.equal(canConnect('a', 'c', edges), true);
  assert.equal(canConnect('c', 'd', edges), true);
});

test('workflowPayload clears inactive provider/model/systemPrompt when a named agent is bound', () => {
  const nodes = [
    {
      id: 't1',
      position: { x: 0, y: 0 },
      data: {
        label: 'Step 1',
        agentId: 'analyst-agent',
        provider: 'local-echo',
        model: 'wrong-override',
        systemPrompt: 'ignored prompt',
        config: { prompt: 'run report', extra: 42 },
      },
    },
    {
      id: 't2',
      position: { x: 300, y: 0 },
      data: {
        label: 'Step 2',
        agentId: '',
        provider: 'openai',
        model: 'gpt-4o-mini',
        systemPrompt: 'custom system',
        config: { fileName: 'out.txt' },
      },
    },
  ];
  const edges = [{ id: 'e-1', source: 't1', target: 't2' }];
  const payload = workflowPayload('wf-1', ' My Flow ', 'desc', { timeoutMs: 0 }, nodes, edges);

  assert.equal(payload.name, 'My Flow');
  assert.equal(payload.tasks[0].agentId, 'analyst-agent');
  assert.equal(payload.tasks[0].provider, '');
  assert.equal(payload.tasks[0].model, '');
  assert.equal(payload.tasks[0].systemPrompt, '');
  assert.deepEqual(payload.tasks[0].input, { prompt: 'run report', extra: 42 });

  assert.equal(payload.tasks[1].agentId, undefined);
  assert.equal(payload.tasks[1].provider, 'openai');
  assert.equal(payload.tasks[1].model, 'gpt-4o-mini');
  assert.equal(payload.tasks[1].systemPrompt, 'custom system');
  assert.deepEqual(payload.tasks[1].dependencies, ['t1']);
});

test('normalizeGraphSnapshot ignores live status and detects empty renamed drafts', () => {
  const emptyA = normalizeGraphSnapshot(undefined, 'Untitled Workflow', '', { timeoutMs: 0 }, [], []);
  const emptyB = normalizeGraphSnapshot(undefined, 'Renamed Draft', '', { timeoutMs: 0 }, [], []);
  assert.notEqual(emptyA, emptyB);

  const pending = normalizeGraphSnapshot('wf-1', 'Flow', '', { timeoutMs: 0 }, [
    { id: 't1', position: { x: 0, y: 0 }, data: { label: 'A', status: 'PENDING' } },
  ], []);
  const running = normalizeGraphSnapshot('wf-1', 'Flow', '', { timeoutMs: 0 }, [
    { id: 't1', position: { x: 0, y: 0 }, data: { label: 'A', status: 'RUNNING' } },
  ], []);
  assert.equal(pending, running);
});

test('workflowPayload rejects invalid task input JSON without corrupting structure', () => {
  assert.throws(
    () => workflowPayload('wf-1', 'Flow', '', { timeoutMs: 0 }, [
      { id: 't1', position: { x: 0, y: 0 }, data: { label: 'Bad', inputText: '{not-json' } },
    ], []),
    /Task input for Bad must be a valid JSON object/
  );
  assert.throws(
    () => workflowPayload('wf-1', 'Flow', '', { timeoutMs: 0 }, [
      { id: 't1', position: { x: 0, y: 0 }, data: { label: 'Arr', inputText: '[1,2]' } },
    ], []),
    /Task input for Arr must be a JSON object/
  );
});

test('computeAutoLayout places topological columns left-to-right', () => {
  const nodes = [
    { id: 'a', position: { x: 0, y: 0 }, data: {} },
    { id: 'b', position: { x: 0, y: 0 }, data: {} },
    { id: 'c', position: { x: 0, y: 0 }, data: {} },
  ];
  const edges = [
    { source: 'a', target: 'b' },
    { source: 'b', target: 'c' },
  ];
  const pos = computeAutoLayout(nodes, edges, 376, 170);
  assert.ok(pos.get('a').x < pos.get('b').x);
  assert.ok(pos.get('b').x < pos.get('c').x);
});

