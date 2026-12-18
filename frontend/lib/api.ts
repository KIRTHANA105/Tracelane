// Typed client for the ClearSet backend (via the same-origin /api/v1 proxy).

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
  | { kind: "response"; httpStatus: number; body: T | ApiErrorBody | null }
  | { kind: "network_error"; message: string };

export async function getJSON<T>(path: string): Promise<ApiResult<T>> {
  try {
    const res = await fetch(`/api/v1${path}`, { cache: "no-store", headers: { Accept: "application/json" } });
    let body: T | ApiErrorBody | null = null;
    try {
      body = (await res.json()) as T | ApiErrorBody;
    } catch {
      body = null;
    }
    return { kind: "response", httpStatus: res.status, body };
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

export type Batch = { id: string; status: string };

export type NetworkNode = {
  bank_id: string;
  bank_code: string;
  name: string;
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

export type Loaded<T> = { ok: true; data: T; truncated?: boolean } | { ok: false; reason: string };

/** Reads a paginated list endpoint page by page (the API caps a page at 100). */
export async function getAllPages<T>(path: string, maxPages = 10): Promise<Loaded<T[]>> {
  const items: T[] = [];
  let cursor: string | null = null;
  for (let page = 0; page < maxPages; page++) {
    const sep = path.includes("?") ? "&" : "?";
    const url: string = `${path}${sep}limit=100${cursor ? `&cursor=${encodeURIComponent(cursor)}` : ""}`;
    const res = await getJSON<{ data: T[]; page: { next_cursor: string | null } }>(url);
    if (res.kind === "network_error") return { ok: false, reason: res.message };
    if (res.httpStatus !== 200 || !res.body || isApiError(res.body)) {
      const msg = res.body && isApiError(res.body) ? res.body.error.message : `HTTP ${res.httpStatus}`;
      return { ok: false, reason: msg };
    }
    items.push(...res.body.data);
    cursor = res.body.page.next_cursor;
    if (!cursor) return { ok: true, data: items };
  }
  return { ok: true, data: items, truncated: true };
}

export async function loadOne<T>(path: string): Promise<Loaded<T>> {
  const res = await getJSON<T>(path);
  if (res.kind === "network_error") return { ok: false, reason: res.message };
  if (res.httpStatus !== 200 || !res.body || isApiError(res.body)) {
    const msg = res.body && isApiError(res.body) ? res.body.error.message : `HTTP ${res.httpStatus}`;
    return { ok: false, reason: msg };
  }
  return { ok: true, data: res.body as T };
}

export type Account = {
  id: string;
  bank_id: string;
  currency: string;
  kind: string;
  available_balance_minor: number;
  reserved_balance_minor: number;
};
