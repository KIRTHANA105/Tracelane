// Typed client for the ClearSet backend (via the same-origin /api/v1 proxy).

import { parseJsonExact } from "./jsonexact.ts";

export type HealthResponse = {
  status: string;
  service: string;
  simulated: boolean;
};

export type CheckResult = { status: "ok" | "fail"; detail?: string };

export type ReadyResponse = {
  status: "ready" | "not_ready";
  checks: Record<string, CheckResult>;
};

export type ApiErrorBody = { error: { code: string; message: string } };

/** Outcome of one request: either an HTTP response (any status) or a network failure. */
export type ApiResult<T> =
  | { kind: "response"; httpStatus: number; body: T | ApiErrorBody | null; unsafe: number }
  | { kind: "network_error"; message: string };

/**
 * `exact` keeps integers above 2^53 exact as bigint (see jsonexact.ts). Only a caller that formats money with BigInt
 * should ask for it; every other caller gets plain numbers, as before.
 */
export async function getJSON<T>(path: string, exact = false): Promise<ApiResult<T>> {
  try {
    const res = await fetch(`/api/v1${path}`, { cache: "no-store", headers: { Accept: "application/json" } });
    let body: T | ApiErrorBody | null = null;
    let unsafe = 0;
    try {
      if (exact) {
        const parsed = parseJsonExact(await res.text());
        body = parsed.value as T | ApiErrorBody;
        unsafe = parsed.unsafe;
      } else {
        body = (await res.json()) as T | ApiErrorBody;
      }
    } catch {
      body = null;
    }
    return { kind: "response", httpStatus: res.status, body, unsafe };
  } catch (err) {
    return { kind: "network_error", message: err instanceof Error ? err.message : String(err) };
  }
}

export function isApiError(body: unknown): body is ApiErrorBody {
  return typeof body === "object" && body !== null && "error" in body;
}

// ---- Dashboard types (shapes taken from docs/api.md and real responses) ----

export type Bank = { id: string; bank_code: string; name: string; status: string; is_system: boolean };

export type Payment = {
  id: string;
  external_ref: string;
  payer_bank_id: string;
  payee_bank_id: string;
  amount_minor: number; // integer minor units (paise)
  currency: string;
  priority: number;
  status: string;
  reversed: boolean;
  created_at: string;
};

export type Batch = { id: string; status: string; payment_count: number; total_amount_minor: number };

export type NetworkNode = {
  bank_id: string;
  bank_code: string;
  name: string;
  status: string;
  has_account: boolean;
  available_balance_minor: number;
  open_outgoing_count: number;
  open_outgoing_minor: number;
  open_incoming_minor: number;
  insufficient_liquidity: boolean;
};

export type NetworkEdge = {
  payer_bank_id: string;
  payee_bank_id: string;
  payment_count: number;
  total_minor: number;
  open_count: number;
};

export type NetworkResponse = {
  disclaimer: string;
  snapshot: { as_of: string; bank_count: number; payment_count: number };
  nodes: NetworkNode[];
  edges: NetworkEdge[];
  components: { bank_ids: string[]; size: number }[];
  totals: { payment_count: number; open_count: number; insufficient_liquidity_bank_count: number };
};

/** `unsafe`: integers above 2^53 that could not be kept exact (only counted when read with exact = true). */
export type Loaded<T> = { ok: true; data: T; truncated?: boolean; unsafe?: number } | { ok: false; reason: string };

/** Reads a paginated list endpoint page by page (the API caps a page at 100). */
export async function getAllPages<T>(path: string, maxPages = 10, exact = false): Promise<Loaded<T[]>> {
  const items: T[] = [];
  let cursor: string | null = null;
  let unsafe = 0;
  for (let page = 0; page < maxPages; page++) {
    const sep = path.includes("?") ? "&" : "?";
    const url: string = `${path}${sep}limit=100${cursor ? `&cursor=${encodeURIComponent(cursor)}` : ""}`;
    const res = await getJSON<{ data: T[]; page: { next_cursor: string | null } }>(url, exact);
    if (res.kind === "network_error") return { ok: false, reason: res.message };
    if (res.httpStatus !== 200 || !res.body || isApiError(res.body)) {
      const msg = res.body && isApiError(res.body) ? res.body.error.message : `HTTP ${res.httpStatus}`;
      return { ok: false, reason: msg };
    }
    items.push(...res.body.data);
    unsafe += res.unsafe;
    cursor = res.body.page.next_cursor;
    if (!cursor) return { ok: true, data: items, ...(unsafe > 0 ? { unsafe } : {}) };
  }
  return { ok: true, data: items, truncated: true, ...(unsafe > 0 ? { unsafe } : {}) };
}

export async function loadOne<T>(path: string, exact = false): Promise<Loaded<T>> {
  const res = await getJSON<T>(path, exact);
  if (res.kind === "network_error") return { ok: false, reason: res.message };
  if (res.httpStatus !== 200 || !res.body || isApiError(res.body)) {
    const msg = res.body && isApiError(res.body) ? res.body.error.message : `HTTP ${res.httpStatus}`;
    return { ok: false, reason: msg };
  }
  return { ok: true, data: res.body as T, ...(res.unsafe > 0 ? { unsafe: res.unsafe } : {}) };
}

export type Account = {
  id: string;
  bank_id: string;
  currency: string;
  kind: string;
  available_balance_minor: number;
  reserved_balance_minor: number;
};
