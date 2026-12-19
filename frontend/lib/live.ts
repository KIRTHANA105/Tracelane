"use client";

import { useEffect, useState } from "react";
import {
  getAllPages, loadOne,
  type Account, type Bank, type Batch, type Loaded, type NetworkResponse, type Payment,
} from "@/lib/api";

/** Which backend resources a page needs. Only these are requested. */
export type Need = {
  banks?: boolean; accounts?: boolean; payments?: boolean; network?: boolean; batches?: boolean;
  /**
   * Keep integers above 2^53 exact: such fields arrive as bigint even though the types say number. Only the Reports page
   * sets this, because it formats and sums money with BigInt; no other page should.
   */
  exact?: boolean;
  /** Most pages of 100 rows to read from each list (default 10). A list longer than that is reported as truncated. */
  maxPages?: number;
};

export type Live = {
  loading: boolean;
  at: Date | null;
  banks: Loaded<Bank[]> | null;
  accounts: Loaded<Account[]> | null;
  payments: Loaded<Payment[]> | null;
  network: Loaded<NetworkResponse> | null;
  batches: Loaded<Batch[]> | null;
};

const EMPTY: Live = { loading: true, at: null, banks: null, accounts: null, payments: null, network: null, batches: null };

/**
 * Loads the requested resources from the real API (again whenever `refreshToken` changes, keeping the old data on
 * screen until the new arrives). A failed resource is reported, never faked.
 */
export function useLive(need: Need, refreshToken = 0): Live {
  const key = JSON.stringify(need);
  const [state, setState] = useState<Live>(EMPTY);

  useEffect(() => {
    let cancelled = false;
    const n = JSON.parse(key) as Need;
    (async () => {
      const [banks, accounts, payments, network, batches] = await Promise.all([
        n.banks ? getAllPages<Bank>("/banks", n.maxPages ?? 10, n.exact) : null,
        n.accounts ? getAllPages<Account>("/accounts", n.maxPages ?? 10, n.exact) : null,
        n.payments ? getAllPages<Payment>("/payments", n.maxPages ?? 10, n.exact) : null,
        n.network ? loadOne<NetworkResponse>("/analysis/network?status=SETTLED", n.exact) : null,
        n.batches ? getAllPages<Batch>("/clearing/batches", n.maxPages ?? 10, n.exact) : null,
      ]);
      if (!cancelled) setState({ loading: false, at: new Date(), banks, accounts, payments, network, batches });
    })();
    return () => { cancelled = true; };
  }, [key, refreshToken]);

  return state;
}

export function dataOf<T>(l: Loaded<T> | null): T | null {
  return l && l.ok ? l.data : null;
}

export function failures(live: Live): string[] {
  return [live.banks, live.accounts, live.payments, live.network, live.batches]
    .flatMap((l) => (l && !l.ok ? [l.reason] : []));
}
