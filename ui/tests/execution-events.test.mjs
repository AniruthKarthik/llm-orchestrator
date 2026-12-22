import assert from 'node:assert/strict';
import test from 'node:test';
import {
  filterExecutionEvents,
  getExecutionEvents,
  getScopedExecutionEvents,
} from '../src/lib/executionEvents.ts';

const event = { id: 'b', type: 'TASK_STARTED', workflowId: 'wf', timestamp: '2026-01-01T00:00:00Z' };

test('filters events without a payload', () => {
  assert.deepEqual(getExecutionEvents([event], [], 'failed'), { totalEvents: 1, visibleEvents: [] });
  assert.deepEqual(getExecutionEvents([event], [], 'STARTED').visibleEvents, [event]);
});

test('deduplicates live and persisted events and sorts newest first', () => {
  const older = { ...event, id: 'a', timestamp: '2025-12-31T23:59:59Z' };
  const tied = { ...event, id: 'c' };
  const live = { ...event, payload: { text: 'latest detail' } };
  assert.deepEqual(getExecutionEvents([event, older, tied], [live], ''), {
    totalEvents: 3,
    visibleEvents: [tied, live, older],
  });
  assert.deepEqual(getExecutionEvents([event], [live], 'DETAIL').visibleEvents, [live]);
});

test('scopes events strictly to selected run and prefers persisted status on collision', () => {
  const persisted = [
    { id: 'e1', runId: 'run-a', type: 'TASK_COMPLETED', workflowId: 'wf-1', taskId: 'shared', timestamp: '2026-01-01T00:00:02Z' },
  ];
  const live = [
    { id: 'e1', runId: 'run-a', type: 'TASK_RUNNING', workflowId: 'wf-1', taskId: 'shared', timestamp: '2026-01-01T00:00:02Z' },
    { id: 'e2', runId: 'run-b', type: 'TASK_STARTED', workflowId: 'wf-2', taskId: 'foreign-step', timestamp: '2026-01-01T00:00:03Z' },
    { id: 'e3', runId: 'run-a', type: 'TASK_WAITING_FOR_APPROVAL', workflowId: 'wf-1', taskId: 'gate', timestamp: '2026-01-01T00:00:04Z' },
  ];
  const merged = getScopedExecutionEvents(persisted, live, 'run-a');
  assert.equal(merged.length, 2);
  assert.equal(merged[0].id, 'e3');
  assert.equal(merged[1].type, 'TASK_COMPLETED');

  // Filtering a frozen snapshot still applies search and category cleanly
  assert.deepEqual(filterExecutionEvents(merged, 'nonexistent', 'ALL'), []);
  assert.equal(filterExecutionEvents(merged, '', 'APPROVAL').length, 1);
});
