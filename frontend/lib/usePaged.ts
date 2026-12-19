"use client";

import { useCallback, useEffect, useRef, useState } from "react";
import { describeFailure, request, type Failure, type Readable } from "@/lib/http";

type Page<T> = { data: T[]; page: { next_cursor: string | null } };

export type Paged<T> = {
  items: T[];
  loading: boolean; // the first page
  loadingMore: boolean;
  problem: Readable | null;
  hasMore: boolean;
  loadMore: () => void;
  reload: () => void;
};

type Loaded<T> = { path: string; items: T[]; cursor: string | null; failure: Failure | null };

/**
 * A keyset-paged list endpoint, one page at a time. Changing `path` (for example a filter) starts again from the
 * first page and shows the loading state, never the rows of the old filter. `reload()` re-reads from the first page
 * and keeps the old rows on screen until the new ones arrive. Changing `refreshToken` does the same from outside.
 */
export function usePaged<T>(path: string, pageSize = 50, refreshToken = 0): Paged<T> {
  const [loaded, setLoaded] = useState<Loaded<T> | null>(null);
  const [loadingMore, setLoadingMore] = useState(false);
  const [tick, setTick] = useState(0);
  const cursorRef = useRef<string | null>(null);
  const pathRef = useRef(path);
  const urlOf = useCallback((after: string | null) => `${path}${path.includes("?") ? "&" : "?"}limit=${pageSize}${after ? `&cursor=${encodeURIComponent(after)}` : ""}`, [path, pageSize]);

  useEffect(() => {
    pathRef.current = path;
    const ctl = new AbortController();
    (async () => {
      const res = await request<Page<T>>("GET", urlOf(null), undefined, { signal: ctl.signal }).catch(() => null);
      if (!res || ctl.signal.aborted) return;
      if (res.ok) {
        cursorRef.current = res.body.page.next_cursor;
        setLoaded({ path, items: res.body.data, cursor: res.body.page.next_cursor, failure: null });
      } else {
        cursorRef.current = null;
        setLoaded((old) => ({ path, items: old && old.path === path ? old.items : [], cursor: null, failure: res.failure }));
      }
    })();
    return () => ctl.abort();
  }, [path, urlOf, tick, refreshToken]);

  const loadMore = useCallback(() => {
    const after = cursorRef.current;
    if (!after) return;
    const forPath = path;
    setLoadingMore(true);
    void (async () => {
      const res = await request<Page<T>>("GET", urlOf(after));
      setLoadingMore(false);
      if (pathRef.current !== forPath) return; // the filter changed meanwhile
      if (res.ok) {
        cursorRef.current = res.body.page.next_cursor;
        setLoaded((old) => (old && old.path === forPath ? { ...old, items: [...old.items, ...res.body.data], cursor: res.body.page.next_cursor, failure: null } : old));
      } else setLoaded((old) => (old && old.path === forPath ? { ...old, failure: res.failure } : old));
    })();
  }, [path, urlOf]);

  const reload = useCallback(() => setTick((t) => t + 1), []);

  const current = loaded && loaded.path === path ? loaded : null;
  return {
    items: current?.items ?? [],
    loading: current === null,
    loadingMore,
    problem: current?.failure ? describeFailure(current.failure) : null,
    hasMore: current?.cursor != null,
    loadMore,
    reload,
  };
}
