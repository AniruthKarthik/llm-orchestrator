import type { WsEvent } from '@/hooks/useWebSocket';

function eventKey(event: WsEvent) {
  return event.id ?? JSON.stringify([event.timestamp, event.type, event.workflowId, event.taskId]);
}

export function getExecutionEvents(history: WsEvent[], live: WsEvent[], filter: string) {
  const events = new Map<string, WsEvent>();
  for (const event of [...history, ...live]) {
    events.set(eventKey(event), event);
  }

  const query = filter.toLowerCase();
  const visibleEvents = Array.from(events.values())
    .filter((event) =>
      event.type.toLowerCase().includes(query) ||
      (JSON.stringify(event.payload) ?? '').toLowerCase().includes(query)
    )
    .sort((a, b) => Date.parse(b.timestamp) - Date.parse(a.timestamp) || eventKey(b).localeCompare(eventKey(a)));

  return { totalEvents: events.size, visibleEvents };
}
