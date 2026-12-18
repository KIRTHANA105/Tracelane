"use client";

import { useEffect, useState } from "react";
import {
  getAllPages, loadOne,
  type Account, type Bank, type Batch, type Loaded, type NetworkResponse, type Payment,
} from "@/lib/api";

/** Which backend resources a page needs. Only these are requested. */
export type Need = { banks?: boolean; accounts?: boolean; payments?: boolean; network?: boolean; batches?: boolean };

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

/** Loads the requested resources once from the real API. A failed resource is reported, never faked. */
export function useLive(need: Need): Live {
  const key = JSON.stringify(need);
  const [state, setState] = useState<Live>(EMPTY);

  useEffect(() => {
    let cancelled = false;
    const n = JSON.parse(key) as Need;
    (async () => {
      const [banks, accounts, payments, network, batches] = await Promise.all([
        n.banks ? getAllPages<Bank>("/banks") : null,
        n.accounts ? getAllPages<Account>("/accounts") : null,
        n.payments ? getAllPages<Payment>("/payments") : null,
        n.network ? loadOne<NetworkResponse>("/analysis/network?status=SETTLED") : null,
        n.batches ? getAllPages<Batch>("/clearing/batches") : null,
      ]);
      if (!cancelled) setState({ loading: false, at: new Date(), banks, accounts, payments, network, batches });
    })();
    return () => { cancelled = true; };
  }, [key]);

  return state;
}

export function dataOf<T>(l: Loaded<T> | null): T | null {
  return l && l.ok ? l.data : null;
}

export function failures(live: Live): string[] {
  return [live.banks, live.accounts, live.payments, live.network, live.batches]
    .flatMap((l) => (l && !l.ok ? [l.reason] : []));
}
