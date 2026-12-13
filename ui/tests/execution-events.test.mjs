import assert from 'node:assert/strict';
import test from 'node:test';
import { getExecutionEvents } from '../src/lib/executionEvents.ts';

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
