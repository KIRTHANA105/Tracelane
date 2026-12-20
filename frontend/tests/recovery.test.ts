import { test } from "node:test";
import assert from "node:assert/strict";
import { barShares, dependencyProblem, milliSlots, notBestText, optimizeBody, orderedBlocks, requiredProblem, type Recovery, type StrategyBlock } from "../lib/recovery.ts";

const A = "11111111-1111-4111-8111-111111111111", B = "22222222-2222-4222-8222-222222222222";

test("optimize body leaves empty lists out", () => {
  assert.deepEqual(optimizeBody({ dependencies: [], required: [] }), {});
  assert.deepEqual(optimizeBody({ dependencies: [{ payment_id: A, depends_on_payment_id: B }], required: [{ payment_id: B, by_slot: 2 }] }),
    { recovery: { dependencies: [{ payment_id: A, depends_on_payment_id: B }], required: [{ payment_id: B, by_slot: 2 }] } });
});

test("dependency and required checks", () => {
  assert.equal(dependencyProblem([], { payment_id: A, depends_on_payment_id: A }), "A payment cannot depend on itself.");
  assert.equal(dependencyProblem([{ payment_id: A, depends_on_payment_id: B }], { payment_id: A, depends_on_payment_id: B }), "That dependency is already listed.");
  assert.equal(dependencyProblem([], { payment_id: A, depends_on_payment_id: B }), null);
  assert.equal(requiredProblem([], A, "", 10), null);
  assert.equal(requiredProblem([], A, "9", 10), null);
  assert.notEqual(requiredProblem([], A, "10", 10), null);
  assert.notEqual(requiredProblem([], A, "1.5", 10), null);
  assert.notEqual(requiredProblem([{ payment_id: A }], A, "", 10), null);
});

test("milli-slots and bar shares are integer-exact", () => {
  assert.equal(milliSlots(1500), "1.5");
  assert.equal(milliSlots(2000), "2");
  assert.equal(milliSlots(333), "0.333");
  assert.equal(milliSlots(null), "—");
  assert.deepEqual(barShares([5, 10, null, 0]), [5000, 10000, 0, 0]);
  assert.deepEqual(barShares([0, 0]), [0, 0]);
});

test("not-best cases become sentences from the API's own values", () => {
  assert.match(notBestText({ kind: "LOWER_OBJECTIVE", message: "", optimizer_objective: 120, better: [{ strategy: "FIFO", objective_total: 100 }] }), /FIFO \(100\).*optimizer \(120\)/);
  assert.match(notBestText({ kind: "WORSE_ON_METRIC", metric: "max_delay_slots", better_is: "lower", optimizer_value: 4, better: [{ strategy: "PRIORITY", value: 2 }] }), /maximum delay.*Priority \(2\).*\(4\)/);
  assert.equal(notBestText({ kind: "NO_SCHEDULE", message: "The optimizer returned no schedule (INFEASIBLE)." }), "The optimizer returned no schedule (INFEASIBLE).");
});

test("blocks must be the four strategies in order", () => {
  const b = (strategy: string) => ({ strategy }) as unknown as StrategyBlock;
  const r = (names: string[]) => ({ strategies: names.map(b) }) as unknown as Recovery;
  assert.notEqual(orderedBlocks(r(["FIFO", "PRIORITY", "FEASIBLE_FIRST", "CP_SAT"])), null);
  assert.equal(orderedBlocks(r(["PRIORITY", "FIFO", "FEASIBLE_FIRST", "CP_SAT"])), null);
  assert.equal(orderedBlocks(r(["FIFO"])), null);
});
