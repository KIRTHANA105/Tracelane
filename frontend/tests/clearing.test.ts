import { test } from "node:test";
import assert from "node:assert/strict";
import {
  POLL, canCalculate, canCancel, canRun, decide, isFinished, ledgerTotals, pickBatch, positionWord, progressOf,
  type Batch, type BatchStatus, type PollState, type ResultSummary,
} from "../lib/clearing.ts";

const batch = (id: string, status: BatchStatus): Batch => ({
  id, batch_ref: id, strategy: "FIFO", status, payment_count: 1, total_amount_minor: 100, created_at: "2026-01-01T00:00:00Z",
  calculated_at: null, started_at: null, completed_at: null, failure_reason: null, cancel_reason: null,
});

test("which actions a batch status allows follows the API's status graph", () => {
  const all: BatchStatus[] = ["CREATED", "CALCULATED", "RUNNING", "COMPLETED", "FAILED", "CANCELLED"];
  assert.deepEqual(all.filter(canCalculate), ["CREATED"]);
  assert.deepEqual(all.filter(canRun), ["CALCULATED"]);
  assert.deepEqual(all.filter(canCancel), ["CREATED", "CALCULATED"]);
  assert.deepEqual(all.filter(isFinished), ["COMPLETED", "FAILED", "CANCELLED"]);
});

test("pickBatch prefers a running batch, then a calculated one, then the newest", () => {
  assert.equal(pickBatch([]), null);
  assert.equal(pickBatch([batch("a", "COMPLETED"), batch("b", "CALCULATED"), batch("c", "RUNNING")])?.id, "c");
  assert.equal(pickBatch([batch("a", "COMPLETED"), batch("b", "CALCULATED")])?.id, "b");
  assert.equal(pickBatch([batch("a", "COMPLETED"), batch("b", "FAILED")])?.id, "a");
});

const summary = (over: Partial<ResultSummary>): ResultSummary => ({
  payments: 10, passes: 2, settled_count: 0, settled_amount_minor: 0, unsettled_count: 0, unsettled_amount_minor: 0, skipped_count: 0, not_attempted_count: 10, ...over,
});

test("progress counts a payment as attempted once it was settled, left waiting or skipped", () => {
  const p = progressOf(summary({ settled_count: 3, unsettled_count: 2, skipped_count: 1, not_attempted_count: 4 }));
  assert.deepEqual(p, { total: 10, settled: 3, waiting: 2, notAttempted: 4, pass: 2, attemptedBasisPoints: 6000 });
});

test("progress at the start, at the end, and for an empty batch never leaves 0..100%", () => {
  assert.equal(progressOf(summary({ passes: 0 })).attemptedBasisPoints, 0);
  assert.equal(progressOf(summary({ settled_count: 10, not_attempted_count: 0 })).attemptedBasisPoints, 10000);
  assert.equal(progressOf(summary({ payments: 0, not_attempted_count: 0 })).attemptedBasisPoints, 0);
  assert.equal(progressOf(summary({ settled_count: 20, not_attempted_count: 0 })).attemptedBasisPoints, 10000); // clamped
  assert.equal(progressOf(summary({ payments: 3, settled_count: 1, not_attempted_count: 2 })).attemptedBasisPoints, 3333); // integer, rounded down
});

const fresh: PollState = { failures: 0, startedAt: 1_000 };

test("polling continues at the normal interval while the batch runs", () => {
  const r = decide(fresh, { kind: "running" }, 2_000);
  assert.deepEqual(r.decision, { action: "continue", delayMs: POLL.intervalMs });
  assert.equal(r.state.failures, 0);
});

test("polling stops when the batch finishes, whatever happened before", () => {
  const r = decide({ failures: 2, startedAt: 1_000 }, { kind: "finished" }, 5_000);
  assert.deepEqual(r.decision, { action: "stop", reason: "finished" });
  assert.equal(r.state.failures, 0);
});

test("failed polls back off, then stop as lost contact on the third in a row", () => {
  const a = decide(fresh, { kind: "error", notFound: false }, 2_000);
  assert.deepEqual(a.decision, { action: "continue", delayMs: 2000 });
  const b = decide(a.state, { kind: "error", notFound: false }, 3_000);
  assert.deepEqual(b.decision, { action: "continue", delayMs: 4000 });
  const c = decide(b.state, { kind: "error", notFound: false }, 4_000);
  assert.deepEqual(c.decision, { action: "stop", reason: "lost_contact" });
});

test("one good poll between failures resets the count", () => {
  const a = decide(fresh, { kind: "error", notFound: false }, 2_000);
  const ok = decide(a.state, { kind: "running" }, 3_000);
  assert.equal(ok.state.failures, 0);
  const b = decide(ok.state, { kind: "error", notFound: false }, 4_000);
  assert.deepEqual(b.decision, { action: "continue", delayMs: 2000 });
});

test("the back-off never exceeds its cap", () => {
  const cfg = { ...POLL, maxFailures: 99 };
  let s: PollState = fresh;
  for (let i = 0; i < 10; i++) {
    const r = decide(s, { kind: "error", notFound: false }, 2_000, cfg);
    s = r.state;
    assert.ok(r.decision.action === "continue" && r.decision.delayMs <= POLL.maxBackoffMs);
  }
});

test("a missing batch stops at once and a run that goes on too long is given up on", () => {
  assert.deepEqual(decide(fresh, { kind: "error", notFound: true }, 2_000).decision, { action: "stop", reason: "not_found" });
  assert.deepEqual(decide(fresh, { kind: "running" }, fresh.startedAt + POLL.maxRunMs).decision.action, "continue"); // exactly at the limit
  assert.deepEqual(decide(fresh, { kind: "running" }, fresh.startedAt + POLL.maxRunMs + 1).decision, { action: "stop", reason: "gave_up" });
});

test("ledger totals are exact and flag an unbalanced transaction", () => {
  const ok = ledgerTotals([{ account_id: "a", debit_minor: 12_345, credit_minor: 0 }, { account_id: "b", debit_minor: 0, credit_minor: 12_345 }]);
  assert.deepEqual(ok, { debit: 12345n, credit: 12345n, balanced: true });
  const bad = ledgerTotals([{ account_id: "a", debit_minor: 100, credit_minor: 0 }, { account_id: "b", debit_minor: 0, credit_minor: 99 }]);
  assert.equal(bad.balanced, false);
  // beyond 2^53 a float sum would round; bigint does not
  const big = ledgerTotals([{ account_id: "a", debit_minor: 9_007_199_254_740_991, credit_minor: 0 }, { account_id: "b", debit_minor: 2, credit_minor: 0 }, { account_id: "c", debit_minor: 0, credit_minor: 9_007_199_254_740_991 }]);
  assert.equal(big.debit, 9007199254740993n);
  assert.equal(big.balanced, false);
  assert.deepEqual(ledgerTotals([]), { debit: 0n, credit: 0n, balanced: true });
});

test("a net position reads as receives, pays or even", () => {
  assert.equal(positionWord(5), "receives");
  assert.equal(positionWord(-5), "pays");
  assert.equal(positionWord(0), "even");
});
