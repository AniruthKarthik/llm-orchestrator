import type { WsEvent } from '@/hooks/useWebSocket';

function eventKey(event: WsEvent) {
  return event.id ?? JSON.stringify([event.timestamp, event.type, event.workflowId, event.runId, event.taskId]);
}

export function mergeExecutionEvents(history: WsEvent[], live: WsEvent[], preferHistory = false): WsEvent[] {
  const events = new Map<string, WsEvent>();
  const first = preferHistory ? live : history;
  const second = preferHistory ? history : live;
  for (const event of [...first, ...second]) {
    events.set(eventKey(event), event);
  }
  return Array.from(events.values()).sort(
    (a, b) => Date.parse(b.timestamp) - Date.parse(a.timestamp) || eventKey(b).localeCompare(eventKey(a)),
  );
}

export function filterExecutionEvents(
  events: WsEvent[],
  filter: string,
  category = 'ALL',
): WsEvent[] {
  const query = filter.trim().toLowerCase();
  const cat = category.toUpperCase();
  return events.filter((event) => {
    if (cat !== 'ALL') {
      const upperType = event.type.toUpperCase();
      const matchesCat = upperType.includes(cat) || (cat === 'APPROVAL' && upperType.includes('WAITING'));
      if (!matchesCat) return false;
    }
    if (!query) return true;
    return (
      event.type.toLowerCase().includes(query) ||
      (event.taskId ?? '').toLowerCase().includes(query) ||
      (event.runId ?? '').toLowerCase().includes(query) ||
      (JSON.stringify(event.payload) ?? '').toLowerCase().includes(query)
    );
  });
}

export function getExecutionEvents(history: WsEvent[], live: WsEvent[], filter: string) {
  const merged = mergeExecutionEvents(history, live, false);
  const visibleEvents = filterExecutionEvents(merged, filter, 'ALL');
  return { totalEvents: merged.length, visibleEvents };
}

export function getScopedExecutionEvents(
  persisted: WsEvent[],
  live: WsEvent[],
  runId: string | null,
): WsEvent[] {
  if (!runId) return mergeExecutionEvents(persisted, live, false);
  const scopedPersisted = persisted.filter((e) => !e.runId || e.runId === runId);
  const scopedLive = live.filter((e) => e.runId === runId);
  return mergeExecutionEvents(scopedPersisted, scopedLive, true);
}
