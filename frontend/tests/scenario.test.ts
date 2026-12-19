import { test } from "node:test";
import assert from "node:assert/strict";
import { canAdd, checkDisruption, checkScenarioForm, pageOf, signed, MAX_DISRUPTIONS, type Disruption } from "../lib/scenario.ts";

const U1 = "11111111-1111-4111-8111-111111111111";

test("scenario form: seed is required and whole", () => {
  const ok = checkScenarioForm({ name: " Hub outage ", seed: "42", horizon: "10", slotMinutes: "60" });
  assert.deepEqual(ok, { ok: true, value: { name: "Hub outage", seed: 42, horizon_slots: 10, slot_minutes: 60 } });
  for (const [k, v] of [["seed", ""], ["seed", "-1"], ["seed", "1.5"], ["horizon", "0"], ["horizon", "51"], ["slotMinutes", "1441"], ["name", "  "]] as const) {
    const r = checkScenarioForm({ name: "n", seed: "1", horizon: "10", slotMinutes: "60", [k]: v });
    assert.equal(r.ok, false, `${k}=${v}`);
  }
});

test("payment delay must be shorter than the horizon", () => {
  const f = { payment_id: U1, delay_slots: "9" };
  assert.deepEqual(checkDisruption("PAYMENT_DELAY", f, 10), { ok: true, value: { type: "PAYMENT_DELAY", payment_id: U1, delay_slots: 9 } });
  const r = checkDisruption("PAYMENT_DELAY", { ...f, delay_slots: "10" }, 10);
  assert.equal(!r.ok && !!r.errors.delay_slots, true);
  assert.equal(checkDisruption("PAYMENT_DELAY", { delay_slots: "1" }, 10).ok, false); // no payment chosen
});

test("payment failure needs only a payment", () => {
  assert.deepEqual(checkDisruption("PAYMENT_FAILURE", { payment_id: U1 }, 10), { ok: true, value: { type: "PAYMENT_FAILURE", payment_id: U1 } });
  assert.equal(checkDisruption("PAYMENT_FAILURE", {}, 10).ok, false);
});

test("liquidity shock sends integer paise", () => {
  assert.deepEqual(checkDisruption("LIQUIDITY_SHOCK", { bank_id: U1, amount: "19.99" }, 10), { ok: true, value: { type: "LIQUIDITY_SHOCK", bank_id: U1, amount_minor: 1999 } });
  const r = checkDisruption("LIQUIDITY_SHOCK", { bank_id: U1, amount: "1.999" }, 10);
  assert.equal(!r.ok && /two decimal/.test(r.errors.amount), true);
});

test("bank outage may last the whole horizon but not longer", () => {
  assert.equal(checkDisruption("BANK_OUTAGE", { bank_id: U1, duration_slots: "10" }, 10).ok, true);
  assert.equal(checkDisruption("BANK_OUTAGE", { bank_id: U1, duration_slots: "11" }, 10).ok, false);
  assert.equal(checkDisruption("BANK_OUTAGE", { bank_id: U1, duration_slots: "0" }, 10).ok, false);
});

test("increased volume checks count, amount range and spread", () => {
  const good = { count: "50", min_amount: "100", max_amount: "900.50", spread_slots: "3" };
  assert.deepEqual(checkDisruption("INCREASED_VOLUME", good, 10), { ok: true, value: { type: "INCREASED_VOLUME", count: 50, min_amount_minor: 10000, max_amount_minor: 90050, spread_slots: 3 } });
  assert.equal(checkDisruption("INCREASED_VOLUME", { ...good, count: "1001" }, 10).ok, false);
  const swapped = checkDisruption("INCREASED_VOLUME", { ...good, min_amount: "1000" }, 10);
  assert.equal(!swapped.ok && !!swapped.errors.min_amount, true);
  assert.equal(checkDisruption("INCREASED_VOLUME", { ...good, spread_slots: "11" }, 10).ok, false);
});

test("a scenario holds at most 20 disruptions and none after the first result", () => {
  const many: Disruption[] = Array.from({ length: MAX_DISRUPTIONS }, () => ({ type: "PAYMENT_FAILURE" as const, payment_id: U1 }));
  assert.equal(canAdd(many.slice(1), false).ok, true);
  assert.equal(canAdd(many, false).ok, false);
  assert.equal(canAdd([], true).ok, false);
});

test("paging a long list reveals it step by step", () => {
  const all = Array.from({ length: 230 }, (_, i) => i);
  assert.deepEqual(pageOf(all, 15, 15).more, 15);
  assert.equal(pageOf(all, 15, 15).rows.length, 15);
  assert.equal(pageOf(all, 225, 15).more, 5);
  assert.equal(pageOf(all, 240, 15).rows.length, 230);
  assert.equal(pageOf(all, 240, 15).more, 0);
  assert.equal(pageOf([], 15, 15).more, 0);
});

test("signed differences", () => {
  assert.equal(signed(3), "+3");
  assert.equal(signed(-2), "−2");
  assert.equal(signed(0), "0");
});
