// Recovery optimization (Phase 7): the types of POST /scenarios/{id}/optimize and GET /scenarios/{id}/comparison
// (docs/api.md, "Recovery optimization") and pure helpers for the Compare strategies section. Unit-tested.
//
// Nothing here computes a result: every number shown comes from the service's stored answer. The helpers only pick,
// order and format what the API returned, and scale bars from integers.

export const RECOVERY_STRATEGIES = ["FIFO", "PRIORITY", "FEASIBLE_FIRST", "CP_SAT"] as const;
export type RecoveryStrategy = (typeof RECOVERY_STRATEGIES)[number];
export type Outcome = "COMPLETED" | "OPTIMAL" | "FEASIBLE" | "INFEASIBLE" | "NO_SOLUTION_FOUND";

/** The API caps a problem at this many payments that can settle (422 optimization_too_large). */
export const MAX_RECOVERY_PAYMENTS = 40;

export type RecoveryMetrics = {
  payments_total: number;
  settled_count: number;
  unsettled_count: number;
  failed_count: number;
  rejected_count: number;
  settled_amount_minor: number;
  unsettled_amount_minor: number;
  completion_basis_points: number | null;
  total_delay_slots: number;
  average_delay_milli_slots: number | null;
  max_delay_slots: number | null;
  peak_liquidity_requirement_minor: number;
  priority_weighted_lateness: number;
  late_settled_count: number;
  unsettled_past_deadline_count: number;
  recovery_slots: number | null;
  recovery_minutes: number | null;
};

export type Objective = { total: number; delay_cost: number; lateness_cost: number; liquidity_cost: number; unsettled_cost: number };

export type ConstraintNote = { kind: string; payment_ids: string[]; bank_ids: string[]; message: string; feasible_without_it?: boolean | null };
export type Explanation = {
  summary: string;
  static_findings: ConstraintNote[];
  conflict: ConstraintNote[];
  conflict_minimal: boolean | null;
  relaxations: ConstraintNote[];
  note: string;
};

export type StrategyBlock = {
  strategy: RecoveryStrategy;
  outcome: Outcome;
  has_schedule: boolean;
  requirements_met: boolean | null;
  unmet_requirements: Record<string, unknown>[];
  objective: Objective | null;
  metrics: RecoveryMetrics | null;
  unsettled: { payment_id: string; reason: string }[];
  solver?: { status: string; gap: number | null; deterministic_time_milli: number; objective_bound: number | null };
  explanation: Explanation | null;
  reproducible: boolean;
};

export type NotBest =
  | { kind: "NO_SCHEDULE"; message: string }
  | { kind: "LOWER_OBJECTIVE"; message: string; optimizer_objective: number; better: { strategy: string; objective_total: number }[] }
  | { kind: "WORSE_ON_METRIC"; metric: string; better_is: "higher" | "lower"; optimizer_value: number; better: { strategy: string; value: number }[] };

export type Comparison = {
  rows: { strategy: RecoveryStrategy; outcome: Outcome; objective_total: number | null; requirements_met: boolean | null; eligible_for_best: boolean }[];
  best_by_objective: { objective_total: number; strategies: RecoveryStrategy[] } | null;
  optimizer_is_best: boolean;
  optimizer_not_best: NotBest[];
  optimizer_notes: { kind: string; message: string }[];
};

export type Recovery = {
  engine_version: string;
  label: string;
  disclaimer: string;
  problem: { sha256: string; eligible_count: number; payment_count: number; horizon_slots: number; slot_minutes: number };
  strategies: StrategyBlock[];
  comparison: Comparison;
};

/** The body of GET /comparison (and of POST /optimize, which adds saved and replay). */
export type ComparisonResponse = {
  scenario_id: string;
  run_id: string;
  result_hash: string;
  problem_sha256: string;
  engine_version: string;
  completed_at: string;
  runtime_ms: Partial<Record<RecoveryStrategy, number>>;
  saved?: boolean;
  replay?: { matches: boolean } | null;
  recovery: Recovery;
};

// ---- Request (dependencies and required payments) ----

export type Dependency = { payment_id: string; depends_on_payment_id: string };
export type Required = { payment_id: string; by_slot?: number };
export type RecoveryInput = { dependencies: Dependency[]; required: Required[] };

/** The optimize body. Empty lists are left out, so the server uses its defaults. */
export function optimizeBody(input: RecoveryInput): Record<string, unknown> {
  const recovery: Record<string, unknown> = {};
  if (input.dependencies.length) recovery.dependencies = input.dependencies;
  if (input.required.length) recovery.required = input.required;
  return Object.keys(recovery).length ? { recovery } : {};
}

/** Why a dependency cannot be added (the server checks again), or null. */
export function dependencyProblem(list: readonly Dependency[], d: Dependency): string | null {
  if (!d.payment_id || !d.depends_on_payment_id) return "Choose both payments.";
  if (d.payment_id === d.depends_on_payment_id) return "A payment cannot depend on itself.";
  if (list.some((x) => x.payment_id === d.payment_id && x.depends_on_payment_id === d.depends_on_payment_id)) return "That dependency is already listed.";
  if (list.length >= 200) return "At most 200 dependencies.";
  return null;
}

/** Why a required payment cannot be added, or null. bySlot is the raw text ("" = by the end of the horizon). */
export function requiredProblem(list: readonly Required[], paymentId: string, bySlot: string, horizon: number): string | null {
  if (!paymentId) return "Choose a payment.";
  if (list.some((x) => x.payment_id === paymentId)) return "That payment is already required.";
  if (bySlot.trim() !== "" && (!/^\d{1,2}$/.test(bySlot.trim()) || Number(bySlot) > horizon - 1)) return `The slot must be a whole number from 0 to ${horizon - 1}.`;
  if (list.length >= 100) return "At most 100 required payments.";
  return null;
}

// ---- Presentation ----

export const STRATEGY_LABEL: Record<RecoveryStrategy, string> = {
  FIFO: "FIFO", PRIORITY: "Priority", FEASIBLE_FIRST: "Feasible first", CP_SAT: "CP-SAT optimizer",
};

export const OUTCOME_TEXT: Record<Outcome, string> = {
  COMPLETED: "Completed (heuristic)",
  OPTIMAL: "Optimal (proven)",
  FEASIBLE: "Feasible (not proven optimal)",
  INFEASIBLE: "Infeasible: no schedule meets every requirement",
  NO_SOLUTION_FOUND: "No solution found within the budget",
};

const METRIC_TEXT: Record<string, string> = {
  settled_count: "settled payments", completion_basis_points: "completion", total_delay_slots: "total delay",
  average_delay_milli_slots: "average delay", max_delay_slots: "maximum delay",
  peak_liquidity_requirement_minor: "peak liquidity", priority_weighted_lateness: "priority-weighted lateness",
  late_settled_count: "late settlements", unsettled_count: "unsettled payments", recovery_slots: "recovery time",
};

/** Milli-slots as slots with up to 3 decimals, from integers: 1500 -> "1.5". null -> "—". */
export function milliSlots(v: number | null): string {
  if (v === null) return "—";
  const whole = Math.trunc(v / 1000), frac = String(Math.abs(v % 1000)).padStart(3, "0").replace(/0+$/, "");
  return frac ? `${whole}.${frac}` : String(whole);
}

/** One plain sentence per case where the optimizer is not the best. */
export function notBestText(n: NotBest): string {
  switch (n.kind) {
    case "NO_SCHEDULE": return n.message;
    case "LOWER_OBJECTIVE":
      return `${n.better.map((b) => `${STRATEGY_LABEL[b.strategy as RecoveryStrategy] ?? b.strategy} (${b.objective_total})`).join(", ")} reached a lower objective than the optimizer (${n.optimizer_objective}) within its budget.`;
    case "WORSE_ON_METRIC": {
      const name = METRIC_TEXT[n.metric] ?? n.metric.replaceAll("_", " ");
      return `On ${name} (${n.better_is} is better), ${n.better.map((b) => `${STRATEGY_LABEL[b.strategy as RecoveryStrategy] ?? b.strategy} (${b.value})`).join(", ")} beat the optimizer (${n.optimizer_value}), even though the optimizer's objective is not worse.`;
    }
  }
}

/** Bar widths in basis points of the largest value (integers; 0 when every value is 0 or missing). */
export function barShares(values: readonly (number | null)[]): number[] {
  const max = values.reduce<number>((m, v) => (v !== null && v > m ? v : m), 0);
  return values.map((v) => (v === null || max === 0 ? 0 : Math.round((v * 10000) / max)));
}

/** The blocks in the fixed order, or an error if the answer is not the four expected strategies. */
export function orderedBlocks(r: Recovery): StrategyBlock[] | null {
  if (r.strategies.length !== RECOVERY_STRATEGIES.length) return null;
  return r.strategies.every((s, i) => s.strategy === RECOVERY_STRATEGIES[i]) ? r.strategies : null;
}
