"use client";

import { useCallback, useEffect, useState } from "react";
import { describeFailure, request, viewState, type Failure, type Readable, type ViewState } from "@/lib/http";

export type Resource<T> = {
  state: ViewState;
  data: T | null;
  problem: Readable | null;
  reload: () => void;
};

/**
 * Loads one GET resource through the proxy: loading, then ready, empty or error. `isEmpty` decides what counts
 * as empty (default: never). Reloads when `path` changes; `reload()` fetches again and keeps the old data on screen.
 */
export function useResource<T>(path: string | null, isEmpty: (data: T) => boolean = () => false): Resource<T> {
  const [data, setData] = useState<T | null>(null);
  const [failure, setFailure] = useState<Failure | null>(null);
  const [loading, setLoading] = useState(path !== null);
  const [tick, setTick] = useState(0);

  useEffect(() => {
    if (path === null) return;
    const ctl = new AbortController();
    (async () => {
      try {
        const res = await request<T>("GET", path, undefined, { signal: ctl.signal });
        if (ctl.signal.aborted) return;
        if (res.ok) { setData(res.body); setFailure(null); } else { setFailure(res.failure); }
      } catch {
        return; // aborted by a newer request or an unmount
      }
      setLoading(false);
    })();
    return () => ctl.abort();
  }, [path, tick]);

  const reload = useCallback(() => { setLoading(true); setTick((t) => t + 1); }, []);
  const count = data !== null && !isEmpty(data) ? 1 : 0;
  return { state: viewState({ loading, failed: failure !== null && data === null, count }), data, problem: failure ? describeFailure(failure) : null, reload };
}
