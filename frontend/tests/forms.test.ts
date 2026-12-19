import { test } from "node:test";
import assert from "node:assert/strict";
import {
  deadlineToIso, mapServerFields, validateBank, validateLiquidity, validatePayment, validateReason, PAYMENT_FIELDS, type PaymentInput,
} from "../lib/forms.ts";
import { fingerprintOf, keyFor, KEY_PATTERN, newKey } from "../lib/idempotency.ts";

const NOW = Date.UTC(2026, 11, 19, 12, 0, 0);
const A = "11111111-1111-4111-8111-111111111111";
const B = "22222222-2222-4222-8222-222222222222";
const good: PaymentInput = { externalRef: " SIM-1 ", payer: A, payee: B, amount: "1,500.50", priority: "3", deadline: "" };

test("a valid payment form becomes a body with integer paise and no float maths", () => {
  const v = validatePayment(good, NOW);
  assert.deepEqual(v.errors, {});
  assert.deepEqual(v.body, { external_ref: "SIM-1", payer_bank_id: A, payee_bank_id: B, amount_minor: 150050, currency: "INR", priority: 3 });
  assert.ok(Number.isSafeInteger(v.body!.amount_minor));
  assert.equal(validatePayment({ ...good, amount: "0.1" }, NOW).body!.amount_minor, 10);
  assert.equal(validatePayment({ ...good, amount: "10,000,000,000,000" }, NOW).body!.amount_minor, 1_000_000_000_000_000);
});

test("every payment field is checked on its own and none sends a request", () => {
  const v = validatePayment({ externalRef: "  ", payer: "", payee: "", amount: "12.345", priority: "9", deadline: "soon" }, NOW);
  assert.equal(v.body, null);
  assert.deepEqual(Object.keys(v.errors).sort(), ["amount", "deadline", "externalRef", "payee", "payer", "priority"]);
  assert.match(v.errors.amount, /two decimal/);
});

test("payer and payee must differ, and the reference is 1 to 100 characters", () => {
  assert.match(validatePayment({ ...good, payee: A }, NOW).errors.payee, /differ/);
  assert.equal(validatePayment({ ...good, externalRef: "x".repeat(100) }, NOW).errors.externalRef, undefined);
  assert.ok(validatePayment({ ...good, externalRef: "x".repeat(101) }, NOW).errors.externalRef);
  // characters, not UTF-16 units: 100 emoji are 200 units but 100 characters
  assert.equal(validatePayment({ ...good, externalRef: "😀".repeat(100) }, NOW).errors.externalRef, undefined);
});

test("control characters in the reference are left for the server to refuse", () => {
  const v = validatePayment({ ...good, externalRef: "SIM\u0007X" }, NOW);
  assert.deepEqual(v.errors, {});
  assert.equal(v.body?.external_ref, "SIM\u0007X");
});

test("a deadline must be a real date and in the future; it is sent as UTC", () => {
  const future = validatePayment({ ...good, deadline: "2099-01-01T10:30" }, NOW);
  assert.deepEqual(future.errors, {});
  assert.match(future.body!.deadline_at!, /^2099-01-01T\d\d:\d\d:00\.000Z$/);
  assert.match(validatePayment({ ...good, deadline: "2020-01-01T10:30" }, NOW).errors.deadline, /future/);
  assert.match(validatePayment({ ...good, deadline: "2026-13-45T10:30" }, NOW).errors.deadline, /date and time/);
  assert.equal(deadlineToIso("not a date"), null);
});

test("bank form: code is 4 to 11 letters or digits and is sent in capitals; name is 1 to 200 characters", () => {
  assert.deepEqual(validateBank({ code: " northb ", name: " North Bank " }).body, { bank_code: "NORTHB", name: "North Bank" });
  for (const code of ["abc", "ABCDEFGHIJKL", "AB CD", "BANKÉ", ""]) assert.ok(validateBank({ code, name: "x" }).errors.code, code);
  assert.ok(validateBank({ code: "ABCD", name: "" }).errors.name);
  assert.ok(validateBank({ code: "ABCD", name: "n".repeat(201) }).errors.name);
});

test("liquidity form: account, direction, amount in rupees and a reason", () => {
  const ok = validateLiquidity({ accountId: A, direction: "TOP_UP", amount: "50,000", reason: " opening " });
  assert.deepEqual(ok.body, { direction: "TOP_UP", amount_minor: 5_000_000, reason: "opening" });
  const bad = validateLiquidity({ accountId: "", direction: "SIDEWAYS", amount: "-5", reason: "" });
  assert.deepEqual(Object.keys(bad.errors).sort(), ["account", "amount", "direction", "reason"]);
});

test("a reason is 1 to 500 characters", () => {
  assert.deepEqual(validateReason("  hold it "), { ok: true, reason: "hold it" });
  assert.equal(validateReason("   ").ok, false);
  assert.equal(validateReason("r".repeat(501)).ok, false);
  assert.equal(validateReason("r".repeat(500)).ok, true);
});

test("server field errors land under the matching inputs, the rest stay for a general line", () => {
  const m = mapServerFields([
    { field: "external_ref", message: "must not contain control characters" },
    { field: "amount_minor", message: "must be greater than 0" },
    { field: "amount_minor", message: "second problem" },
    { field: "currency", message: "only INR is supported" },
  ], PAYMENT_FIELDS);
  assert.deepEqual(m.byInput, { externalRef: "must not contain control characters", amount: "must be greater than 0; second problem" });
  assert.deepEqual(m.rest, [{ field: "currency", message: "only INR is supported" }]);
});

test("the same request keeps its Idempotency-Key; a changed request gets a new one", () => {
  let n = 0;
  const make = () => `key-${++n}`;
  const fp1 = fingerprintOf("/payments", { a: 1 });
  const first = keyFor(null, fp1, make);
  assert.equal(first.key, "key-1");
  const again = keyFor(first.state, fp1, make);
  assert.equal(again.key, "key-1");
  assert.equal(n, 1);
  const changed = keyFor(again.state, fingerprintOf("/payments", { a: 2 }), make);
  assert.equal(changed.key, "key-2");
  const otherPath = keyFor(changed.state, fingerprintOf("/accounts/x/liquidity", { a: 2 }), make);
  assert.equal(otherPath.key, "key-3");
});

test("generated keys are acceptable to the server and different every time", () => {
  const keys = new Set(Array.from({ length: 50 }, () => newKey()));
  assert.equal(keys.size, 50);
  for (const k of keys) assert.match(k, KEY_PATTERN);
});
