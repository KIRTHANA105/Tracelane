// Types of the clearing and settlement endpoints (docs/api.md "Clearing and settlement batches", "Settlement queue",
// "Ledger") and the rules the screens rely on, as pure functions that are unit-tested.

export type BatchStatus = "CREATED" | "CALCULATED" | "RUNNING" | "COMPLETED" | "FAILED" | "CANCELLED";
export const BATCH_STATUSES: readonly BatchStatus[] = ["CREATED", "CALCULATED", "RUNNING", "COMPLETED", "FAILED", "CANCELLED"];
export type Strategy = "FIFO" | "PRIORITY";

export type Batch = {
  id: string;
  batch_ref: string;
  strategy: string;
  status: BatchStatus;
  payment_count: number;
  total_amount_minor: number;
  created_at: string;
  calculated_at: string | null;
  started_at: string | null;
  completed_at: string | null;
  failure_reason: string | null;
  cancel_reason: string | null;
};

export type Member = {
  payment_id: string;
  external_ref: string;
  payer_bank_id: string;
  payee_bank_id: string;
  payer_bank_code: string;
  payee_bank_code: string;
  amount_minor: number;
  priority: number;
  deadline_at: string | null;
  status: string;
  created_at: string;
};

export type BankPosition = {
  bank_id: string;
  bank_code: string;
  gross_out_minor: number;
  gross_in_minor: number;
  net_position_minor: number;
  available_balance_minor: number;
  shortfall_minor: number;
};

export type PairPosition = {
  bank_a_code: string;
  bank_b_code: string;
  a_to_b_minor: number;
  b_to_a_minor: number;
  net_minor: number;
  net_payer_code: string;
  net_payee_code: string;
  gross_minor: number;
  payment_count: number;
};

export type Clearing = {
  payment_count: number;
  gross_total_minor: number;
  bilateral_net_total_minor: number;
  multilateral_net_total_minor: number;
  savings_minor: number;
  savings_percent: string;
  banks: BankPosition[];
  pairs: PairPosition[];
  excluded_payments: { payment_id: string; status: string }[];
};

export type BatchDetail = Batch & { members: Member[]; clearing: Clearing | null; schedule: string[] | null };

export type Attempt = {
  id: string;
  seq: number;
  batch_id: string;
  payment_id: string;
  attempt_no: number;
  pass_no: number;
  result: string; // SETTLED, QUEUED (not settled, waits as DELAYED) or SKIPPED
  reason: string | null;
  created_at: string;
};

export type Outcome = {
  payment_id: string;
  external_ref: string;
  amount_minor: number;
  payment_status: string;
  result: string; // the last attempt in this batch, or NOT_ATTEMPTED
  reason: string | null;
  attempts: number;
  settled_in_pass: number | null;
  settled_at: string | null;
};

export type ResultSummary = {
  payments: number;
  passes: number;
  settled_count: number;
  settled_amount_minor: number;
  unsettled_count: number;
  unsettled_amount_minor: number;
  skipped_count: number;
  not_attempted_count: number;
};

export type Results = { batch: Batch; summary: ResultSummary; outcomes: Outcome[]; attempts: Attempt[] };

export type QueueItem = {
  id: string;
  external_ref: string;
  payer_bank_id: string;
  payee_bank_id: string;
  amount_minor: number;
  priority: number;
  status: string;
  status_reason: string | null;
  created_at: string;
  latest_attempt: Attempt | null;
  open_batch_id: string | null;
};

export type LedgerEntry = { account_id: string; debit_minor: number; credit_minor: number };
export type LedgerTransaction = {
  id: string;
  transaction_type: "SETTLEMENT" | "LIQUIDITY_ADJUSTMENT" | "COMPENSATION";
  payment_id: string | null;
  compensates_id: string | null;
  compensated_by_id: string | null;
  description: string | null;
  created_at: string;
  entries: LedgerEntry[];
};

// ---- What can be done to a batch (the API's status graph) ----

export const canCalculate = (s: BatchStatus): boolean => s === "CREATED";
export const canRun = (s: BatchStatus): boolean => s === "CALCULATED";
export const canCancel = (s: BatchStatus): boolean => s === "CREATED" || s === "CALCULATED";
export const isFinished = (s: BatchStatus): boolean => s === "COMPLETED" || s === "FAILED" || s === "CANCELLED";

/** The most payments one batch may hold (docs/api.md: payment_ids 1 to 1000). */
export const MAX_BATCH_PAYMENTS = 1000;

/** The batch that deserves attention first: one that is running, then one ready to run, then the newest. */
export function pickBatch(batches: readonly Batch[]): Batch | null {
  return batches.find((b) => b.status === "RUNNING") ?? batches.find((b) => b.status === "CALCULATED") ?? batches[0] ?? null;
}

// ---- Progress of a run, from the results endpoint ----

export type Progress = {
  total: number;
  settled: number;
  waiting: number; // attempted and not settled (they get another pass)
  notAttempted: number;
  pass: number; // the highest pass number seen so far; 0 before the first attempt
  attemptedBasisPoints: number; // share of payments attempted at least once, 0..10000
};

export function progressOf(s: ResultSummary): Progress {
  const attempted = s.settled_count + s.unsettled_count + s.skipped_count;
  return {
    total: s.payments,
    settled: s.settled_count,
    waiting: s.unsettled_count,
    notAttempted: s.not_attempted_count,
    pass: s.passes,
    attemptedBasisPoints: s.payments > 0 ? Math.min(10_000, Math.floor((attempted * 10_000) / s.payments)) : 0,
  };
}

// ---- Polling a running batch ----

export type PollConfig = { intervalMs: number; maxFailures: number; maxRunMs: number; maxBackoffMs: number };
export const POLL: PollConfig = { intervalMs: 1000, maxFailures: 3, maxRunMs: 10 * 60 * 1000, maxBackoffMs: 5000 };

export type PollState = { failures: number; startedAt: number };
export type PollEvent = { kind: "running" } | { kind: "finished" } | { kind: "error"; notFound: boolean };
export type PollDecision =
  | { action: "continue"; delayMs: number }
  | { action: "stop"; reason: "finished" | "lost_contact" | "gave_up" | "not_found" };

/**
 * What to do after one poll. Pure: the caller supplies the clock. A finished batch ends polling; a run that is
 * still going on after maxRunMs is given up on (the batch itself keeps running on the server); consecutive
 * failures back off and then stop, so a dead server is not hammered.
 */
export function decide(prev: PollState, ev: PollEvent, now: number, cfg: PollConfig = POLL): { state: PollState; decision: PollDecision } {
  if (ev.kind === "finished") return { state: { ...prev, failures: 0 }, decision: { action: "stop", reason: "finished" } };
  if (ev.kind === "error") {
    if (ev.notFound) return { state: prev, decision: { action: "stop", reason: "not_found" } };
    const failures = prev.failures + 1;
    if (failures >= cfg.maxFailures) return { state: { ...prev, failures }, decision: { action: "stop", reason: "lost_contact" } };
    return { state: { ...prev, failures }, decision: { action: "continue", delayMs: Math.min(cfg.maxBackoffMs, cfg.intervalMs * 2 ** failures) } };
  }
  if (now - prev.startedAt > cfg.maxRunMs) return { state: { ...prev, failures: 0 }, decision: { action: "stop", reason: "gave_up" } };
  return { state: { ...prev, failures: 0 }, decision: { action: "continue", delayMs: cfg.intervalMs } };
}

// ---- A run that has stopped making progress ----

/** Seconds without any new attempt or count change after which a RUNNING batch is called stalled. */
export const STALL_SECONDS = 30;

/** A string that changes whenever the run does something: a new attempt, or any count in the summary. */
export function activitySignature(r: Pick<Results, "summary" | "attempts">): string {
  const s = r.summary;
  const last = r.attempts.length > 0 ? r.attempts[r.attempts.length - 1].seq : 0;
  return `${s.passes}|${s.settled_count}|${s.unsettled_count}|${s.skipped_count}|${s.not_attempted_count}|${last}`;
}

export const isStalled = (idleSec: number): boolean => idleSec >= STALL_SECONDS;

// ---- Ledger ----

/** Debits and credits of a transaction as exact integers: they must be equal (a balanced transaction). */
export function ledgerTotals(entries: readonly LedgerEntry[]): { debit: bigint; credit: bigint; balanced: boolean } {
  let debit = 0n, credit = 0n;
  for (const e of entries) { debit += BigInt(e.debit_minor); credit += BigInt(e.credit_minor); }
  return { debit, credit, balanced: debit === credit };
}

/** A net position as words: positive receives money overall, negative pays. */
export function positionWord(netMinor: number): "receives" | "pays" | "even" {
  return netMinor > 0 ? "receives" : netMinor < 0 ? "pays" : "even";
}
