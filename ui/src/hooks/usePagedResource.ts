import { useCallback, useEffect, useRef, useState } from 'react';
import api from '@/api/client';

interface Page<T> {
  items: T[];
  nextCursor?: string;
  total?: number;
}

export function usePagedResource<T>(
  path: string,
  search: string,
  pollMs?: number,
  extraParams?: Record<string, string>,
) {
  const extraKey = JSON.stringify(extraParams ?? {});
  const filterKey = `${search}\0${extraKey}`;
  const [navigation, setNavigation] = useState({ filterKey, cursors: [''] });
  const cursors = navigation.filterKey === filterKey ? navigation.cursors : [''];
  const after = cursors[cursors.length - 1];
  const [page, setPage] = useState<Page<T>>({ items: [] });
  const [isLoading, setIsLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const refreshRef = useRef<(() => void) | null>(null);

  useEffect(() => {
    const controller = new AbortController();
    let timer: ReturnType<typeof setTimeout> | undefined;
    let inFlight = false;
    let refreshQueued = false;
    const parsedExtra = JSON.parse(extraKey) as Record<string, string>;
    const params: Record<string, string | number> = { limit: 50, after, search };
    for (const [k, v] of Object.entries(parsedExtra)) {
      if (v) params[k] = v;
    }
    const refresh = async () => {
      if (controller.signal.aborted) return;
      if (inFlight) {
        refreshQueued = true;
        return;
      }
      clearTimeout(timer);
      inFlight = true;
      setIsLoading(true);
      try {
        const { data } = await api.get<Page<T>>(path, {
          params,
          signal: controller.signal,
        });
        if (!controller.signal.aborted) {
          setPage(data);
          setError(null);
        }
      } catch (err) {
        if (!controller.signal.aborted) {
          setError(err instanceof Error ? err.message : 'Could not load results');
        }
      } finally {
        inFlight = false;
        if (!controller.signal.aborted) {
          setIsLoading(false);
          if (refreshQueued) {
            refreshQueued = false;
            timer = setTimeout(refresh, 150);
          } else if (pollMs) {
            timer = setTimeout(refresh, pollMs);
          }
        }
      }
    };
    refreshRef.current = () => { void refresh(); };
    void refresh();
    return () => {
      refreshRef.current = null;
      controller.abort();
      clearTimeout(timer);
    };
  }, [path, after, search, pollMs, extraKey]);

  const refresh = useCallback(() => refreshRef.current?.(), []);
  const next = () => {
    if (page.nextCursor) setNavigation({ filterKey, cursors: [...cursors, page.nextCursor] });
  };
  const previous = () => setNavigation({ filterKey, cursors: cursors.slice(0, -1) });
  return {
    data: page.items,
    total: page.total,
    isLoading,
    error,
    refresh,
    next,
    previous,
    hasNext: Boolean(page.nextCursor),
    hasPrevious: cursors.length > 1,
  };
}
