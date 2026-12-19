import { test } from "node:test";
import assert from "node:assert/strict";
import { ACTION_TEXT, availableActions, describeEvent, explain, reasonParts, type HistoryEvent, type PaymentDetail } from "../lib/payment.ts";
import type { Attempt } from "../lib/clearing.ts";
import { STALL_SECONDS, activitySignature, isStalled } from "../lib/clearing.ts";
import { describeFailure, describeMarkFailed, failureFrom } from "../lib/http.ts";

const pay = (over: Partial<PaymentDetail>): PaymentDetail => ({
  id: "p1", external_ref: "SIM-1", payer_bank_id: "a", payee_bank_id: "b", amount_minor: 1000, currency: "INR", priority: 3, deadline_at: null,
  status: "QUEUED", status_reason: null, reversed: false, created_at: "2026-01-01T00:00:00Z", updated_at: "2026-01-01T00:00:00Z", ...over,
});
const ev = (over: Partial<HistoryEvent>): HistoryEvent => ({
  seq: 1, action: "STATUS_CHANGED", actor: "unauthenticated", from_status: "QUEUED", to_status: "HELD", status_reason: null, trigger: null, note: null, at: "2026-01-01T00:00:00Z", ...over,
});
const attempt = (over: Partial<Attempt>): Attempt => ({
  id: "x", seq: 1, batch_id: "b", payment_id: "p1", attempt_no: 1, pass_no: 1, result: "QUEUED", reason: null, created_at: "2026-01-01T00:00:00Z", ...over,
});

test("the actions offered follow the API's table, for every status", () => {
  const all = ["RECEIVED", "VALIDATED", "QUEUED", "HELD", "DELAYED", "SETTLED", "REJECTED", "FAILED"];
  const got = Object.fromEntries(all.map((s) => [s, availableActions(s)]));
  assert.deepEqual(got, {
    RECEIVED: [], VALIDATED: ["CANCEL"], QUEUED: ["HOLD", "CANCEL"], HELD: ["RELEASE", "CANCEL"],
    DELAYED: ["HOLD"], SETTLED: [], REJECTED: [], FAILED: [],
  });
  for (const a of ["HOLD", "RELEASE", "CANCEL"] as const) assert.ok(ACTION_TEXT[a].label.length > 0);
});

test("a reason with a code is split; free text is kept whole", () => {
  assert.deepEqual(reasonParts("INSUFFICIENT_LIQUIDITY: payer SIMB needs 99999, available 30000"), { code: "INSUFFICIENT_LIQUIDITY", text: "payer SIMB needs 99999, available 30000" });
  assert.deepEqual(reasonParts("wrong payer: cancelled"), { code: null, text: "wrong payer: cancelled" });
  assert.deepEqual(reasonParts(null), { code: null, text: "" });
});

test("history events read as plain sentences", () => {
  assert.equal(describeEvent(ev({ action: "PAYMENT_CREATED", from_status: null, to_status: "RECEIVED" })).title, "Payment received");
  assert.equal(describeEvent(ev({ trigger: "CREATE_ENQUEUE", to_status: "QUEUED" })).title, "Placed in the settlement queue");
  const hold = describeEvent(ev({ trigger: "OPERATOR_ACTION:HOLD", status_reason: "checking" }));
  assert.equal(hold.title, "Put on hold by an operator");
  assert.equal(hold.detail, "Reason: checking");
  assert.equal(describeEvent(ev({ trigger: "OPERATOR_ACTION:CANCEL", to_status: "REJECTED" })).title, "Cancelled by an operator");
  assert.equal(describeEvent(ev({ trigger: "SETTLEMENT_ATTEMPT", to_status: "SETTLED" })).title, "Settled");
  assert.equal(describeEvent(ev({ action: "STATUS_REASON_CHANGED", to_status: "DELAYED" })).title, "Another settlement attempt did not succeed");
  assert.equal(describeEvent(ev({ action: "SETTLEMENT_REVERSED", to_status: "SETTLED" })).title, "Settlement reversed");
  assert.equal(describeEvent(ev({ trigger: "SOMETHING_NEW", from_status: "QUEUED", to_status: "FAILED" })).title, "queued to failed");
});

test("explanations use the status, its reason and the attempts, and nothing else", () => {
  assert.equal(explain(pay({}), [], []).headline, "Waiting to be settled");
  const delayed = explain(pay({ status: "DELAYED", status_reason: "INSUFFICIENT_LIQUIDITY: payer A needs 5, available 3" }), [], [attempt({ reason: "INSUFFICIENT_LIQUIDITY: payer A needs 5, available 3" })]);
  assert.equal(delayed.headline, "Attempted, not settled yet");
  assert.ok(delayed.lines.some((l) => l.includes("did not have enough available liquidity") && l.includes("needs 5, available 3")));
  assert.ok(delayed.lines.some((l) => l.startsWith("1 settlement attempt so far")));
  const held = explain(pay({ status: "HELD", status_reason: "checking with ops" }), [ev({ trigger: "OPERATOR_ACTION:HOLD" })], []);
  assert.ok(held.lines.some((l) => l.includes("checking with ops")));
  const settled = explain(pay({ status: "SETTLED" }), [], [attempt({ result: "QUEUED" }), attempt({ id: "y", seq: 2, attempt_no: 2, pass_no: 2, result: "SETTLED" })]);
  assert.ok(settled.lines.some((l) => l.includes("pass 2") && l.includes("attempt 2")));
  assert.equal(explain(pay({ status: "SETTLED", reversed: true }), [], []).headline, "Settled, then reversed");
});

test("a rejected payment says who rejected it: an operator, or the creation checks", () => {
  const byOp = explain(pay({ status: "REJECTED", status_reason: "duplicate" }), [ev({ trigger: "OPERATOR_ACTION:CANCEL", to_status: "REJECTED" })], []);
  assert.ok(byOp.lines[0].startsWith("An operator cancelled it"));
  const onCreate = explain(pay({ status: "REJECTED", status_reason: "NO_PAYER_ACCOUNT: payer has no INR account" }), [ev({ trigger: "CREATE_VALIDATION", to_status: "REJECTED" })], []);
  assert.ok(onCreate.lines[0].includes("the paying bank has no INR account"));
});

test("409 transition_not_allowed names the action and the status and says the payment was reloaded", () => {
  const f = failureFrom(409, { error: { code: "transition_not_allowed", message: "HOLD is not available for a payment in status HELD", details: { action: "HOLD", status: "HELD" } } }, null);
  const r = describeFailure(f);
  assert.equal(r.title, "That action is not available now");
  assert.match(r.detail, /HOLD is not available for a payment that is HELD/);
  assert.match(r.detail, /reloaded/);
});

test("409 stale_status says nothing was applied", () => {
  const r = describeFailure(failureFrom(409, { error: { code: "stale_status", message: "x", details: { expected_status: "QUEUED" } } }, null));
  assert.match(r.title, /changed while this ran/);
  assert.match(r.detail, /no longer QUEUED/);
  assert.match(r.detail, /nothing was applied/);
});

test("409 duplicate_payment, 422 bank_not_found and 409 insufficient_balance are explained", () => {
  assert.match(describeFailure(failureFrom(409, { error: { code: "duplicate_payment", message: "m" } }, null)).detail, /Nothing was created/);
  const nb = describeFailure(failureFrom(422, { error: { code: "bank_not_found", message: "m", fields: [{ field: "payer_bank_id", message: "bank does not exist" }] } }, null));
  assert.match(nb.detail, /The payer bank no longer exists/);
  const ib = describeFailure(failureFrom(409, { error: { code: "insufficient_balance", message: "m", details: { available_minor: 50000, requested_minor: 7000000 } } }, null));
  assert.match(ib.detail, /₹500\.00 available/);
  assert.match(ib.detail, /₹70,000\.00/);
});

test("mark-failed: a live run is explained as 'not stuck', other errors keep their usual text", () => {
  const live = describeMarkFailed(failureFrom(409, { error: { code: "batch_run_in_progress", message: "a live run holds this batch" } }, null));
  assert.equal(live.title, "A live run still holds this batch");
  assert.match(live.detail, /not stuck/);
  assert.match(live.detail, /run lock/);
  const conflict = describeMarkFailed(failureFrom(409, { error: { code: "batch_status_conflict", message: "m", details: { status: "COMPLETED", required_status: "RUNNING" } } }, null));
  assert.match(conflict.detail, /The batch is COMPLETED, but this needs a RUNNING batch/);
});

test("a run is stalled after STALL_SECONDS without any new attempt or count", () => {
  assert.equal(isStalled(STALL_SECONDS - 1), false);
  assert.equal(isStalled(STALL_SECONDS), true);
  const base = { summary: { payments: 4, passes: 1, settled_count: 1, settled_amount_minor: 1, unsettled_count: 1, unsettled_amount_minor: 1, skipped_count: 0, not_attempted_count: 2 }, attempts: [{ seq: 5 }] } as never;
  const same = { ...(base as object) } as never;
  assert.equal(activitySignature(base), activitySignature(same));
  const moved = { summary: (base as { summary: object }).summary, attempts: [{ seq: 5 }, { seq: 6 }] } as never;
  assert.notEqual(activitySignature(base), activitySignature(moved));
  const counted = { summary: { ...(base as { summary: object }).summary, settled_count: 2 }, attempts: [{ seq: 5 }] } as never;
  assert.notEqual(activitySignature(base), activitySignature(counted));
});
