// Scenario API types and the input rules of docs/api.md ("Scenarios"), as pure functions.
// The server stays the judge: these checks only save a round trip and point at the right field.

import { parseRupees } from "./money.ts";

export const DISRUPTION_TYPES = ["PAYMENT_DELAY", "PAYMENT_FAILURE", "LIQUIDITY_SHOCK", "BANK_OUTAGE", "INCREASED_VOLUME"] as const;
export type DisruptionType = (typeof DISRUPTION_TYPES)[number];
export const MAX_DISRUPTIONS = 20;
export const STRATEGIES = ["FIFO", "PRIORITY"] as const;
export type Strategy = (typeof STRATEGIES)[number];

export type Disruption = {
  type: DisruptionType;
  payment_id?: string;
  bank_id?: string;
  delay_slots?: number;
  duration_slots?: number;
  amount_minor?: number;
  count?: number;
  min_amount_minor?: number;
  max_amount_minor?: number;
  spread_slots?: number;
};

export type SnapshotInfo = { id: string; as_of: string; bank_count: number; payment_count: number; size_bytes: number; sha256: string; created_at: string };

export type ResultSummary = { id: string; strategy: Strategy; engine_version: string; result_hash: string; completed_at: string };

export type Scenario = {
  id: string;
  name: string;
  seed: number;
  horizon_slots: number;
  slot_minutes: number;
  snapshot: SnapshotInfo;
  disruptions: Disruption[];
  config_locked: boolean;
  results_count: number;
  results?: ResultSummary[];
  disclaimer: string;
  created_at: string;
};

export type Metrics = {
  payments_total: number;
  settled_count: number;
  settled_amount_minor: number;
  unsettled_count: number;
  unsettled_amount_minor: number;
  failed_count: number;
  rejected_count: number;
  completion_basis_points: number | null;
  total_delay_slots: number;
  max_delay_slots: number | null;
  deadlines_missed_count: number;
  attempts_count: number;
};

export type AffectedChange = "NO_LONGER_SETTLES" | "SETTLES_LATER" | "NOW_SETTLES";
export type AffectedPayment = {
  payment_id: string;
  external_ref: string;
  amount_minor: number;
  change: AffectedChange;
  cause: "TARGETED" | "KNOCK_ON";
  baseline_status: string;
  baseline_slot: number | null;
  disrupted_status: string;
  disrupted_slot: number | null;
  blocking_reason: string | null;
};

export type PotentialExposure = {
  label: string;
  disclaimer: string;
  by_trigger: { payment_id: string; exposed_payment_ids: string[] }[];
  overlap_with_confirmed: { both: string[]; exposed_not_confirmed: string[]; confirmed_not_exposed: string[] };
};

export type Simulation = {
  engine_version: string;
  strategy: Strategy;
  seed: number;
  horizon_slots: number;
  slot_minutes: number;
  disclaimer: string;
  snapshot: { sha256: string; as_of: string; bank_count: number; payment_count: number };
  disruptions: Disruption[];
  generated_payments: { payment_id: string; external_ref: string; amount_minor: number; arrival_slot: number }[];
  baseline: { metrics: Metrics; slots_run: number[] };
  disrupted: { metrics: Metrics; slots_run: number[] };
  affected: { label: string; payments: AffectedPayment[]; summary: { count: number; no_longer_settles: number; settles_later: number; now_settles: number } };
  potential_exposure: PotentialExposure | null;
};

export type Replay = { matches: boolean; previous_result_id: string; previous_result_hash: string; added_result_row: boolean };

/** What POST /analyze and GET /scenarios/{id}?strategy= both give once the result envelope is flattened. */
export type ResultView = {
  result_id: string;
  strategy: Strategy;
  result_hash: string;
  engine_version: string;
  completed_at: string;
  saved: boolean | null; // null: read back, not computed now
  replay: Replay | null;
  simulation: Simulation;
};

// ---- Input rules ----

export type Checked<T> = { ok: true; value: T } | { ok: false; errors: Record<string, string> };

const intText = /^\d{1,15}$/;
function int(errors: Record<string, string>, field: string, text: string | undefined, min: number, max: number, label: string): number {
  const t = (text ?? "").trim();
  if (!intText.test(t)) { errors[field] = "Enter a whole number."; return 0; }
  const n = Number(t);
  if (n < min || n > max) errors[field] = `${label} must be ${min === max ? String(min) : `${min} to ${max}`}.`;
  return n;
}

export type ScenarioForm = { name: string; seed: string; horizon: string; slotMinutes: string };
export type ScenarioBody = { name: string; seed: number; horizon_slots: number; slot_minutes: number };

export function checkScenarioForm(f: ScenarioForm): Checked<ScenarioBody> {
  const errors: Record<string, string> = {};
  const name = f.name.trim();
  if (name.length < 1 || name.length > 200) errors.name = "Give the scenario a name of 1 to 200 characters.";
  const seed = int(errors, "seed", f.seed, 0, Number.MAX_SAFE_INTEGER, "The seed");
  const horizon = int(errors, "horizon", f.horizon, 1, 50, "The horizon");
  const slot = int(errors, "slotMinutes", f.slotMinutes, 1, 1440, "A slot");
  if (Object.keys(errors).length) return { ok: false, errors };
  return { ok: true, value: { name, seed, horizon_slots: horizon, slot_minutes: slot } };
}

/** Raw text of one disruption form, by field name. */
export type DisruptionForm = Partial<Record<"payment_id" | "bank_id" | "delay_slots" | "duration_slots" | "amount" | "count" | "min_amount" | "max_amount" | "spread_slots", string>>;

export function checkDisruption(type: DisruptionType, f: DisruptionForm, horizon: number): Checked<Disruption> {
  const errors: Record<string, string> = {};
  const need = (field: "payment_id" | "bank_id", label: string): string => {
    const v = (f[field] ?? "").trim();
    if (!v) errors[field] = `Choose ${label}.`;
    return v;
  };
  const rupees = (field: "amount" | "min_amount" | "max_amount"): number => {
    const r = parseRupees(f[field] ?? "");
    if (!r.ok) { errors[field] = r.error; return 0; }
    return r.minor;
  };
  let d: Disruption;
  switch (type) {
    case "PAYMENT_DELAY":
      d = { type, payment_id: need("payment_id", "a payment"), delay_slots: int(errors, "delay_slots", f.delay_slots, 1, Math.min(50, Math.max(horizon - 1, 1)), "The delay") };
      if (horizon < 2) errors.delay_slots = "A delay needs a scenario of at least 2 slots.";
      break;
    case "PAYMENT_FAILURE":
      d = { type, payment_id: need("payment_id", "a payment") };
      break;
    case "LIQUIDITY_SHOCK":
      d = { type, bank_id: need("bank_id", "a bank"), amount_minor: rupees("amount") };
      break;
    case "BANK_OUTAGE":
      d = { type, bank_id: need("bank_id", "a bank"), duration_slots: int(errors, "duration_slots", f.duration_slots, 1, Math.min(50, horizon), "The outage") };
      break;
    case "INCREASED_VOLUME": {
      const min = rupees("min_amount"), max = rupees("max_amount");
      if (!errors.min_amount && !errors.max_amount && min > max) errors.min_amount = "The smallest amount must not exceed the largest.";
      d = { type, count: int(errors, "count", f.count, 1, 1000, "The number of payments"), min_amount_minor: min, max_amount_minor: max, spread_slots: int(errors, "spread_slots", f.spread_slots, 1, Math.min(50, horizon), "The spread") };
      break;
    }
  }
  if (Object.keys(errors).length) return { ok: false, errors };
  return { ok: true, value: d };
}

/** Whether another disruption of this kind can still be added, and why not. */
export function canAdd(disruptions: readonly Disruption[], locked: boolean): { ok: true } | { ok: false; reason: string } {
  if (locked) return { ok: false, reason: "The first result is saved, so the disruptions are fixed. Copy the scenario to change them." };
  if (disruptions.length >= MAX_DISRUPTIONS) return { ok: false, reason: `A scenario holds at most ${MAX_DISRUPTIONS} disruptions.` };
  return { ok: true };
}

export const TYPE_LABEL: Record<DisruptionType, string> = {
  PAYMENT_DELAY: "Payment delay",
  PAYMENT_FAILURE: "Payment failure",
  LIQUIDITY_SHOCK: "Liquidity shock",
  BANK_OUTAGE: "Bank outage",
  INCREASED_VOLUME: "Increased volume",
};

export const CHANGE_LABEL: Record<AffectedChange, string> = {
  NO_LONGER_SETTLES: "No longer settles",
  SETTLES_LATER: "Settles later",
  NOW_SETTLES: "Now settles",
};

/** The signed difference of two counts: "+3", "−2", "0". */
export function signed(delta: number): string {
  return delta > 0 ? `+${delta}` : delta < 0 ? `−${-delta}` : "0";
}

/** Rows of one page of a long list: the first `shown` of `all`, and how many more a click reveals. */
export function pageOf<T>(all: readonly T[], shown: number, step: number): { rows: T[]; more: number } {
  const rows = all.slice(0, shown);
  return { rows, more: Math.min(step, all.length - rows.length) };
}
