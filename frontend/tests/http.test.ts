import { test } from "node:test";
import assert from "node:assert/strict";
import { describeFailure, failureFrom, parseRetryAfter, viewState, type Failure } from "../lib/http.ts";

const http = (status: number, code: string, message = "msg", extra: Record<string, unknown> = {}, retry: string | null = null): Failure =>
  failureFrom(status, { error: { code, message, ...extra } }, retry);

test("Retry-After accepts whole seconds only", () => {
  assert.equal(parseRetryAfter("5"), 5);
  assert.equal(parseRetryAfter(" 12 "), 12);
  for (const bad of [null, "", "0", "-3", "1.5", "Wed, 21 Oct 2026 07:28:00 GMT", "99999"]) assert.equal(parseRetryAfter(bad), null, String(bad));
});

test("failureFrom copes with bodies that are not the API envelope", () => {
  const f = failureFrom(500, "<html>boom</html>", null);
  assert.equal(f.kind === "http" && f.code, "http_500");
  assert.equal(f.kind === "http" && f.fields.length, 0);
  const g = failureFrom(400, { error: { code: "validation_failed", message: "bad", fields: [{ field: "seed", message: "is required" }, { nope: 1 }] } }, null);
  assert.deepEqual(g.kind === "http" && g.fields, [{ field: "seed", message: "is required" }]);
});

test("409 scenario_locked offers a new scenario", () => {
  const r = describeFailure(http(409, "scenario_locked"));
  assert.equal(r.action, "new_scenario");
  assert.match(r.title, /can no longer change/);
});

test("409 snapshot_limit_reached says what the limit is and that nothing is deleted", () => {
  const r = describeFailure(http(409, "snapshot_limit_reached", "x", { details: { limit: 1000, stored: 1000 } }));
  assert.match(r.detail, /1,000 of 1,000/);
  assert.match(r.detail, /never deleted/);
});

test("422 shock_exceeds_balance shows rupees, not paise", () => {
  const r = describeFailure(http(422, "shock_exceeds_balance", "x", { details: { available_minor: 1000000, amount_minor: 2000000 } }));
  assert.match(r.detail, /₹10,000\.00 available/);
  assert.match(r.detail, /shock was ₹20,000\.00/);
});

test("422 simulation_too_large names the attempt limit", () => {
  const r = describeFailure(http(422, "simulation_too_large", "x", { details: { max_attempts: 25000 } }));
  assert.match(r.detail, /25,000/);
  assert.match(r.detail, /Nothing was saved/);
});

test("422 from the simulator keeps the server's message", () => {
  const r = describeFailure(http(422, "payment_not_disruptable", "only a QUEUED or DELAYED payment can be delayed or failed"));
  assert.match(r.title, /cannot be delayed or failed/);
  assert.match(r.detail, /only a QUEUED or DELAYED/);
});

test("429 shows the Retry-After wait", () => {
  const r = describeFailure(http(429, "simulation_capacity_reached", "2 simulations are already running", { details: { max_concurrent_simulations: 2 } }, "5"));
  assert.equal(r.retryAfterSec, 5);
  assert.equal(r.action, "retry");
  assert.match(r.detail, /Try again in 5 seconds/);
  assert.match(r.detail, /Up to 2 can run at once/);
  assert.equal(r.tone, "warn");
});

test("429 without Retry-After still says to wait", () => {
  const r = describeFailure(http(429, "run_capacity_reached"));
  assert.equal(r.retryAfterSec, null);
  assert.match(r.detail, /shortly/);
});

test("503 and 502 are retryable and carry the reference", () => {
  const a = describeFailure(http(503, "analysis_unavailable", "the analysis service is not available.", {}, "5"));
  assert.equal(a.action, "retry");
  assert.equal(a.retryAfterSec, 5);
  assert.doesNotMatch(a.detail, /\.\./);
  const b = describeFailure(http(502, "analysis_error", "unusable answer", { details: { ref: "abc123" } }));
  assert.match(b.detail, /abc123/);
});

test("400 validation errors list the fields", () => {
  const f = failureFrom(400, { error: { code: "validation_failed", message: "request validation failed", fields: [{ field: "seed", message: "is required" }] } }, null);
  const r = describeFailure(f);
  assert.deepEqual(r.fields, [{ field: "seed", message: "is required" }]);
  assert.match(r.detail, /seed: is required/);
});

test("a network failure is explained, not hidden", () => {
  const r = describeFailure({ kind: "network", message: "Failed to fetch" });
  assert.equal(r.tone, "error");
  assert.equal(r.action, "retry");
  assert.match(r.detail, /Failed to fetch/);
});

test("an unknown error code falls back to the server message", () => {
  const r = describeFailure(http(418, "teapot", "I am a teapot"));
  assert.equal(r.detail, "I am a teapot");
});

test("viewState picks loading, error, empty or ready", () => {
  assert.equal(viewState({ loading: true, failed: false, count: 0 }), "loading");
  assert.equal(viewState({ loading: true, failed: true, count: 9 }), "loading");
  assert.equal(viewState({ loading: false, failed: true, count: 0 }), "error");
  assert.equal(viewState({ loading: false, failed: false, count: 0 }), "empty");
  assert.equal(viewState({ loading: false, failed: false, count: 3 }), "ready");
});

test("409 batch_status_conflict names the current and the required status and offers no repeat button", () => {
  const r = describeFailure(http(409, "batch_status_conflict", "batch is COMPLETED", { details: { status: "COMPLETED", required_status: "CALCULATED" } }));
  assert.equal(r.detail, "The batch is COMPLETED, but this needs a CALCULATED batch. The batch has been reloaded, so its current state is shown.");
  assert.equal(r.action, undefined);
});

test("409 batch_run_in_progress points to the Settlement page", () => {
  const r = describeFailure(http(409, "batch_run_in_progress"));
  assert.match(r.title, /already being run/);
  assert.match(r.detail, /Nothing was started twice/);
});

test("429 run_capacity_reached says how many runs fit and carries the wait", () => {
  const r = describeFailure(http(429, "run_capacity_reached", "too many runs", { details: { max_concurrent_runs: 2 } }, "5"));
  assert.equal(r.retryAfterSec, 5);
  assert.equal(r.action, "retry");
  assert.match(r.detail, /Up to 2 can run at once/);
  assert.match(r.detail, /Try again in 5 seconds/);
});

test("422 no_eligible_payments explains what can be batched", () => {
  const r = describeFailure(http(422, "no_eligible_payments"));
  assert.match(r.detail, /QUEUED or DELAYED/);
});

test("503 service_busy keeps its Retry-After and offers a retry", () => {
  const r = describeFailure(http(503, "service_busy", "busy", {}, "3"));
  assert.equal(r.action, "retry");
  assert.equal(r.retryAfterSec, 3);
});

test("409 batch_ref_taken tells the user to pick another reference", () => {
  const r = describeFailure(http(409, "batch_ref_taken", "a batch with this batch_ref already exists"));
  assert.match(r.title, /reference is already used/);
  assert.match(r.detail, /leave it empty/);
});

test("the 429 message reads as sentences: one full stop, then the wait", () => {
  const r = describeFailure(http(429, "run_capacity_reached", "1 batch runs are already in progress; retry later", { details: { max_concurrent_runs: 1 } }, "5"));
  assert.equal(r.detail, "Up to 1 can run at once. 1 batch runs are already in progress; retry later. Try again in 5 seconds.");
});
