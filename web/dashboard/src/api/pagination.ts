import { useCallback, useMemo, useState } from 'react';
import { keepPreviousData, useQuery } from '@tanstack/react-query';
import type { ListResponse } from './types';

/**
 * Cursor pagination helper for `{object:"list", data, has_more, next_cursor}` endpoints.
 *
 * Keeps a stack of `starting_after` cursors so the user can go forward and back. Resets to
 * the first page whenever the filters (part of the query key) change.
 */
export function useCursorList<T>(
  key: readonly unknown[],
  fetchPage: (cursor: { limit: number; starting_after?: string }) => Promise<ListResponse<T>>,
  opts: { limit?: number; enabled?: boolean; refetchInterval?: number | false | ((page?: ListResponse<T>) => number | false) } = {},
) {
  const limit = opts.limit ?? 20;
  const filterKey = JSON.stringify(key);
  const [state, setState] = useState<{ filterKey: string; stack: string[] }>({ filterKey, stack: [] });
  // Reset the cursor stack synchronously when filters change.
  const stack = state.filterKey === filterKey ? state.stack : [];
  if (state.filterKey !== filterKey) setState({ filterKey, stack: [] });

  const cursor = stack[stack.length - 1];
  const query = useQuery({
    queryKey: [...key, { limit, starting_after: cursor ?? null }],
    queryFn: () => fetchPage({ limit, starting_after: cursor }),
    placeholderData: keepPreviousData,
    enabled: opts.enabled ?? true,
    refetchInterval: typeof opts.refetchInterval === 'function' ? (q) => (opts.refetchInterval as (page?: ListResponse<T>) => number | false)(q.state.data) : opts.refetchInterval,
  });

  const next = useCallback(() => {
    const nc = query.data?.next_cursor ?? lastId(query.data);
    if (query.data?.has_more && nc) setState((s) => ({ filterKey, stack: [...currentStack(s, filterKey), nc] }));
  }, [query.data, filterKey]);

  const prev = useCallback(() => {
    setState((s) => ({ filterKey, stack: currentStack(s, filterKey).slice(0, -1) }));
  }, [filterKey]);

  const first = useCallback(() => setState({ filterKey, stack: [] }), [filterKey]);

  return useMemo(
    () => ({
      ...query,
      items: query.data?.data ?? [],
      page: stack.length + 1,
      hasNext: Boolean(query.data?.has_more),
      hasPrev: stack.length > 0,
      next,
      prev,
      first,
    }),
    [query, stack.length, next, prev, first],
  );
}

function currentStack(s: { filterKey: string; stack: string[] }, filterKey: string): string[] {
  return s.filterKey === filterKey ? s.stack : [];
}

function lastId<T>(page?: ListResponse<T>): string | undefined {
  const last = page?.data[page.data.length - 1] as { id?: string } | undefined;
  return last?.id;
}

/** Fetches up to `most` rows, newest first. `more` says that there are others. */
export async function fetchUpTo<T>(
  most: number,
  fetchPage: (cursor: { limit: number; starting_after?: string }) => Promise<ListResponse<T>>,
): Promise<{ items: T[]; more: boolean }> {
  const items: T[] = [];
  let cursor: string | undefined;
  for (;;) {
    const page = await fetchPage({ limit: Math.min(100, most - items.length), starting_after: cursor });
    items.push(...page.data);
    cursor = page.next_cursor ?? lastId(page);
    if (!page.has_more || !cursor || page.data.length === 0) return { items, more: false };
    if (items.length >= most) return { items, more: true };
  }
}

/**
 * Fetches every page (bounded) — for small reference lists such as connections used in selects.
 */
export async function fetchAllPages<T>(
  fetchPage: (cursor: { limit: number; starting_after?: string }) => Promise<ListResponse<T>>,
  maxPages = 10,
): Promise<T[]> {
  const out: T[] = [];
  let cursor: string | undefined;
  for (let i = 0; i < maxPages; i++) {
    const page = await fetchPage({ limit: 100, starting_after: cursor });
    out.push(...page.data);
    if (!page.has_more) break;
    cursor = page.next_cursor ?? lastId(page);
    if (!cursor) break;
  }
  return out;
}
