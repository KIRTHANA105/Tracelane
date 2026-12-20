// Requests with a body, and readable messages for every error the API can answer with.
// Pure apart from request(): describeFailure, failureFrom and parseRetryAfter are unit-tested.

import { formatMinorBig } from "./format.ts";

export type FieldError = { field: string; message: string };

export type Failure =
  | { kind: "network"; message: string }
  | {
      kind: "http";
      status: number;
      code: string;
      message: string;
      fields: FieldError[];
      details: Record<string, unknown>;
      retryAfterSec: number | null;
    };

export type Outcome<T> =
  | { ok: true; status: number; body: T; replayed: boolean }
  | { ok: false; failure: Failure };

/** Retry-After as whole seconds. Only the delta-seconds form is used by this API; anything else is ignored. */
export function parseRetryAfter(value: string | null): number | null {
  if (value === null || !/^\d{1,5}$/.test(value.trim())) return null;
  const sec = Number(value);
  return sec >= 1 && sec <= 3600 ? sec : null;
}

function isRecord(v: unknown): v is Record<string, unknown> {
  return typeof v === "object" && v !== null && !Array.isArray(v);
}

/** Builds a Failure from an HTTP error answer. A body that is not the API's error envelope still gives a Failure. */
export function failureFrom(status: number, body: unknown, retryAfterHeader: string | null): Failure {
  const err = isRecord(body) && isRecord(body.error) ? body.error : {};
  const fields = Array.isArray(err.fields)
    ? err.fields.flatMap((f): FieldError[] =>
        isRecord(f) && typeof f.field === "string" && typeof f.message === "string" ? [{ field: f.field, message: f.message }] : [])
    : [];
  return {
    kind: "http",
    status,
    code: typeof err.code === "string" ? err.code : `http_${status}`,
    message: typeof err.message === "string" ? err.message : `The server answered HTTP ${status}.`,
    fields,
    details: isRecord(err.details) ? err.details : {},
    retryAfterSec: parseRetryAfter(retryAfterHeader),
  };
}

/** One request through the same-origin /api/v1 proxy. Never throws: a network failure is a Failure. */
export async function request<T>(
  method: "GET" | "POST" | "PATCH",
  path: string,
  body?: unknown,
  opts: { idempotencyKey?: string; signal?: AbortSignal } = {},
): Promise<Outcome<T>> {
  const headers: Record<string, string> = { Accept: "application/json" };
  if (body !== undefined) headers["Content-Type"] = "application/json";
  if (opts.idempotencyKey) headers["Idempotency-Key"] = opts.idempotencyKey;
  try {
    const res = await fetch(`/api/v1${path}`, {
      method,
      headers,
      body: body === undefined ? undefined : JSON.stringify(body),
      cache: "no-store",
      signal: opts.signal,
    });
    let parsed: unknown = null;
    try {
      parsed = await res.json();
    } catch {
      parsed = null;
    }
    if (res.ok && parsed !== null) {
      return { ok: true, status: res.status, body: parsed as T, replayed: res.headers.get("Idempotency-Replayed") === "true" };
    }
    return { ok: false, failure: failureFrom(res.status, parsed, res.headers.get("Retry-After")) };
  } catch (err) {
    if (err instanceof DOMException && err.name === "AbortError") throw err;
    return { ok: false, failure: { kind: "network", message: err instanceof Error ? err.message : String(err) } };
  }
}

// ---- Readable messages ----

export type Readable = {
  title: string;
  detail: string;
  tone: "error" | "warn" | "info";
  retryAfterSec: number | null;
  fields: FieldError[];
  /** What the person can do next, if the screen offers it. */
  action?: "retry" | "new_scenario";
};

const money = (v: unknown): string => (typeof v === "number" && Number.isSafeInteger(v) ? formatMinorBig(v) : "an unknown amount");
const num = (v: unknown): string => (typeof v === "number" ? v.toLocaleString("en-IN") : String(v ?? "?"));

/** Short titles by error code; the server's own message is the detail unless overridden below. */
const TITLES: Record<string, string> = {
  scenario_locked: "This scenario can no longer change",
  scenario_config_changed: "The scenario changed while the simulation ran",
  snapshot_limit_reached: "The snapshot limit is reached",
  simulation_too_large: "This scenario is too large to simulate",
  simulation_capacity_reached: "Too many simulations are running",
  run_capacity_reached: "Too many batch runs are in progress",
  strategy_not_available: "This strategy is not available yet",
  network_too_large: "The network is too large for a snapshot",
  snapshot_too_large: "The snapshot is too large",
  too_many_disruptions: "A scenario holds at most 20 disruptions",
  payment_not_in_snapshot: "That payment is not in the scenario's snapshot",
  payment_not_disruptable: "That payment cannot be delayed or failed",
  bank_not_in_snapshot: "That bank is not in the scenario's snapshot",
  bank_not_active: "Only an active bank can have an outage",
  shock_exceeds_balance: "The shock is larger than the bank's balance",
  delay_beyond_horizon: "The delay is longer than the scenario",
  outage_beyond_horizon: "The outage is longer than the scenario",
  spread_beyond_horizon: "The arrival spread is longer than the scenario",
  duplicate_disruption: "That disruption is already in the scenario",
  conflicting_disruptions: "A payment cannot be both delayed and failed",
  not_enough_banks: "Extra payments need at least two active banks",
  analysis_unavailable: "The analysis service is not available",
  optimization_too_large: "Too many payments to optimize",
  money_too_large_for_optimizer: "Amounts are too large for the optimizer",
  dependency_self: "A payment cannot depend on itself",
  dependency_unknown_payment: "A dependency names a payment that is not in the problem",
  duplicate_dependency: "That dependency is listed twice",
  required_unknown_payment: "A required payment is not in the problem",
  duplicate_required: "That payment is required twice",
  by_slot_beyond_horizon: "The required slot is beyond the scenario's horizon",
  analysis_error: "The analysis service gave an unusable answer",
  snapshot_not_found: "That snapshot does not exist",
  scenario_not_found: "That scenario does not exist",
  result_not_found: "That scenario has no saved result for this strategy",
  service_busy: "The server is busy",
  batch_status_conflict: "That batch is not in the right state for this",
  batch_run_in_progress: "That batch is already being run",
  batch_not_found: "That batch does not exist",
  batch_ref_taken: "That batch reference is already used",
  payment_in_open_batch: "A payment is already in another open batch",
  payment_not_eligible: "A payment cannot join a batch",
  no_eligible_payments: "There is nothing to put in a batch",
  shutting_down: "The server is shutting down",
  backend_unreachable: "The backend is not answering",
  bank_code_taken: "That bank code is already used",
  account_exists: "That bank already has an INR account",
  bank_not_found: "That bank does not exist",
  account_not_found: "That account does not exist",
  payment_not_found: "That payment does not exist",
  duplicate_payment: "That payment reference was already used",
  system_bank_not_allowed: "The funding source cannot be used here",
  funding_source_not_adjustable: "The funding source cannot be adjusted",
  insufficient_balance: "The account does not hold enough",
  idempotency_key_reused: "That request key belongs to a different request",
  transition_not_allowed: "That action is not available now",
  stale_status: "The payment changed while this ran",
};

export function describeFailure(f: Failure): Readable {
  if (f.kind === "network") {
    return { title: "Could not reach the server", detail: `${f.message}. Check that the stack is running, then try again.`, tone: "error", retryAfterSec: null, fields: [], action: "retry" };
  }
  const base = { retryAfterSec: f.retryAfterSec, fields: f.fields };
  const known = TITLES[f.code];

  if (f.status === 429) {
    const wait = f.retryAfterSec ? ` Try again in ${f.retryAfterSec} seconds.` : " Try again shortly.";
    const max = f.details.max_concurrent_simulations ?? f.details.max_concurrent_runs;
    return { ...base, title: known ?? "Too many requests", detail: `${max !== undefined ? `Up to ${num(max)} can run at once. ` : ""}${f.message.replace(/[.\s]+$/, "")}.${wait}`, tone: "warn", action: "retry" };
  }
  if (f.status === 503 || f.status === 502) {
    const ref = typeof f.details.ref === "string" ? ` (reference ${f.details.ref})` : "";
    const wait = f.retryAfterSec ? ` Try again in ${f.retryAfterSec} seconds.` : "";
    return { ...base, title: known ?? "The service is unavailable", detail: `${f.message.replace(/\.$/, "")}${ref}.${wait}`, tone: "error", action: "retry" };
  }
  if (f.code === "validation_failed" || f.code === "malformed_json") {
    return { ...base, title: "Check the highlighted fields", detail: f.fields.length ? f.fields.map((x) => `${x.field}: ${x.message}`).join(" · ") : f.message, tone: "warn" };
  }
  if (f.code === "scenario_locked") {
    return { ...base, title: known!, detail: "Its first result is saved, so its disruptions are fixed and every result stays reproducible. Copy it to a new scenario on the same snapshot to try another idea.", tone: "warn", action: "new_scenario" };
  }
  if (f.code === "snapshot_limit_reached") {
    return { ...base, title: known!, detail: `${num(f.details.stored)} of ${num(f.details.limit)} snapshots are stored. Snapshots are never deleted, so a new scenario cannot take a new snapshot. Reuse a stored one by opening a recent scenario and copying it, or raise SCENARIO_MAX_SNAPSHOTS on the server.`, tone: "warn" };
  }
  if (f.code === "optimization_too_large") {
    return { ...base, title: known!, detail: `This scenario has ${num(f.details.payments)} payments that can settle, and the optimizer takes at most ${num(f.details.max_payments)}, so that solves stay well under its time budget. Nothing was saved. Fail or delay some payments with disruptions in a new scenario, or create the scenario when fewer payments are waiting.`, tone: "warn" };
  }
  if (f.code === "simulation_too_large") {
    return { ...base, title: known!, detail: `The two runs would need more than ${num(f.details.max_attempts)} settlement attempts. Nothing was saved. Shorten the scenario, or remove the increased-volume disruption.`, tone: "warn" };
  }
  if (f.code === "shock_exceeds_balance") {
    return { ...base, title: known!, detail: `The bank had ${money(f.details.available_minor)} available in the snapshot, and the shock was ${money(f.details.amount_minor)}.`, tone: "warn" };
  }
  if (f.code === "scenario_config_changed") {
    return { ...base, title: known!, detail: "A disruption was added while this analysis ran, so its result was not saved. Run the simulation again.", tone: "warn", action: "retry" };
  }
  if (f.code === "batch_status_conflict") {
    const is = typeof f.details.status === "string" ? f.details.status : null;
    const need = typeof f.details.required_status === "string" ? f.details.required_status : null;
    const what = is && need ? `The batch is ${is}, but this needs a ${need} batch.` : `${f.message.replace(/[.\s]+$/, "")}.`;
    return { ...base, title: known!, detail: `${what} The batch has been reloaded, so its current state is shown.`, tone: "warn" };
  }
  if (f.code === "batch_run_in_progress") {
    return { ...base, title: known!, detail: "A run already holds this batch right now. Nothing was started twice. Its progress and result appear on the Settlement page when it ends.", tone: "warn" };
  }
  if (f.code === "batch_ref_taken") {
    return { ...base, title: known!, detail: "Batch references are unique. Choose another one, or leave it empty to have one generated.", tone: "warn" };
  }
  if (f.code === "no_eligible_payments") {
    return { ...base, title: known!, detail: "Only QUEUED or DELAYED payments that are not already in an open batch can be batched. Create a payment, or finish or cancel the open batches first.", tone: "warn" };
  }
  if (f.code === "duplicate_payment") {
    return { ...base, title: known!, detail: "This payer bank already submitted a payment with this reference. Nothing was created. Use a different reference, or open the existing payment.", tone: "warn" };
  }
  if (f.code === "bank_not_found" && f.status === 422) {
    const which = f.fields.map((x) => x.field.replace("_bank_id", "")).join(" and ");
    return { ...base, title: known!, detail: `${which ? `The ${which} bank` : "A bank"} no longer exists, so nothing was created. The list on this page is out of date: reload it and choose again.`, tone: "warn" };
  }
  if (f.code === "system_bank_not_allowed") {
    return { ...base, title: known!, detail: "The simulated funding source (SIMFUND) is not a participant: it cannot send or receive payments.", tone: "warn" };
  }
  if (f.code === "insufficient_balance") {
    return { ...base, title: known!, detail: `The account has ${money(f.details.available_minor)} available and the withdrawal was ${money(f.details.requested_minor)}. Nothing was written.`, tone: "warn" };
  }
  if (f.code === "idempotency_key_reused") {
    return { ...base, title: known!, detail: "The same request key was already used with different contents. Start a new request: change a field, or use the Start another button.", tone: "warn" };
  }
  if (f.code === "transition_not_allowed") {
    const st = typeof f.details.status === "string" ? f.details.status : null;
    const act = typeof f.details.action === "string" ? f.details.action : null;
    const what = st && act ? `${act} is not available for a payment that is ${st}.` : `${f.message.replace(/[.\s]+$/, "")}.`;
    return { ...base, title: known!, detail: `${what} The payment has been reloaded, so its current state and actions are shown.`, tone: "warn" };
  }
  if (f.code === "stale_status") {
    const was = typeof f.details.expected_status === "string" ? f.details.expected_status : null;
    return { ...base, title: known!, detail: `${was ? `It was no longer ${was} when the action reached the database` : "Another request changed it first"}, so nothing was applied. The payment has been reloaded; check its state and try again if the action still makes sense.`, tone: "warn" };
  }
  if (f.status === 404) return { ...base, title: known ?? "Not found", detail: f.message, tone: "warn" };
  return { ...base, title: known ?? (f.status >= 500 ? "Something went wrong on the server" : "The request was refused"), detail: f.message, tone: f.status >= 500 ? "error" : "warn" };
}

/** Which of loading, error, empty and ready a list or panel shows. */
export type ViewState = "loading" | "error" | "empty" | "ready";
export function viewState(s: { loading: boolean; failed: boolean; count: number }): ViewState {
  if (s.loading) return "loading";
  if (s.failed) return "error";
  return s.count === 0 ? "empty" : "ready";
}

/**
 * The mark-failed call refuses with batch_run_in_progress when a live run still holds the batch's lock. In that
 * context it is not "already being run": it means the batch is not stuck, so say that.
 */
export function describeMarkFailed(f: Failure): Readable {
  if (f.kind === "http" && f.code === "batch_run_in_progress") {
    return {
      title: "A live run still holds this batch",
      detail: "The server refused: a running process still holds the batch's run lock, so it is not stuck, only slow or waiting on a database lock. Mark it as failed only after that process has stopped (for example after a server crash or restart).",
      tone: "warn", retryAfterSec: f.retryAfterSec, fields: [],
    };
  }
  return describeFailure(f);
}
