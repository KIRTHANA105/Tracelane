import { test } from "node:test";
import assert from "node:assert/strict";
import { NATIVE_SOURCE, exactReviver, parseJsonExact, tagBigIntegers } from "../lib/jsonexact.ts";

test("an integer above 2^53 stays exact as bigint; a plain JSON.parse rounds it", () => {
  const text = '{"open_incoming_minor":20123456789016666,"n":3,"list":[9007199254740993,5]}';
  assert.equal((JSON.parse(text) as { open_incoming_minor: number }).open_incoming_minor, 20123456789016664, "the trap: a double rounds it");
  const { value, unsafe } = parseJsonExact(text);
  assert.deepEqual(value, { open_incoming_minor: 20123456789016666n, n: 3, list: [9007199254740993n, 5] });
  assert.equal(unsafe, 0);
});

test("ordinary numbers are untouched: safe integers, decimals, strings, null and negatives", () => {
  const { value, unsafe } = parseJsonExact('{"a":9007199254740991,"b":-9007199254740991,"c":1.5,"d":"20123456789016666","e":null,"f":true}');
  assert.deepEqual(value, { a: 9007199254740991, b: -9007199254740991, c: 1.5, d: "20123456789016666", e: null, f: true });
  assert.equal(unsafe, 0);
});

test("the boundary: 2^53 - 1 is a number, 2^53 is a bigint, negatives too", () => {
  const { value } = parseJsonExact("[9007199254740991,9007199254740992,-9007199254740992]");
  assert.deepEqual(value, [9007199254740991, 9007199254740992n, -9007199254740992n]);
});

test("without source text (an older browser) the value stays a double and is counted", () => {
  const state = { unsafe: 0 };
  const revive = exactReviver(state);
  assert.equal(revive("k", 20123456789016664), 20123456789016664);
  assert.equal(state.unsafe, 1);
  assert.equal(revive("k", 5), 5);
  assert.equal(revive("k", "text"), "text");
  assert.equal(state.unsafe, 1, "safe values are not counted");
  assert.equal(revive("k", 1e30, { source: "1e30" }), 1e30, "an exponent literal is not an integer literal");
  assert.equal(state.unsafe, 2);
});

test("invalid JSON still throws, as JSON.parse does", () => {
  assert.throws(() => parseJsonExact("{nope"), SyntaxError);
});

// ---- the scanner path (a runtime without source text) must give the same answers as the native path ----

const SAMPLES = [
  '{"open_incoming_minor":20123456789016666,"n":3,"list":[9007199254740993,5]}',
  '[9007199254740991,9007199254740992,-9007199254740992,-9007199254740991]',
  '{"ref":"20123456789016666","note":"a \\"quoted\\" 12345678901234567 value","x":12345678901234567}',
  '{"a":{"b":[{"c":98765432109876543210}]},"d":-12345678901234567890}',
  '{"dec":12345678901234567.5,"exp":1.2345678901234567e30,"exp2":12345678901234567e2,"zero":0,"neg":-1}',
  '{"unicode":"\\u20b9 12345678901234567","esc":"back\\\\slash 12345678901234567","k12345678901234567":1}',
  '12345678901234567',
  '"just a string 12345678901234567"',
  '[]', '{}', 'null',
];

test("scanner and native paths agree on every sample", () => {
  for (const s of SAMPLES) {
    const native = parseJsonExact(s, true), scanned = parseJsonExact(s, false);
    assert.deepEqual(scanned.value, native.value, s);
    assert.equal(scanned.unsafe, native.unsafe, s);
  }
});

test("scanner: big integers become BigInt, and digits inside strings and keys are left alone", () => {
  const { value, unsafe } = parseJsonExact('{"ref":"20123456789016666","k12345678901234567":12345678901234567,"s":"x\\" 12345678901234567"}', false);
  assert.deepEqual(value, { ref: "20123456789016666", k12345678901234567: 12345678901234567n, s: 'x" 12345678901234567' });
  assert.equal(unsafe, 0);
});

test("scanner: decimals and exponent forms are not integers, so they stay doubles", () => {
  const { value } = parseJsonExact('[12345678901234567.5,1.5e30]', false);
  assert.deepEqual(value, [12345678901234568, 1.5e30]);
});

test("scanner: a string that already starts with the tag is never turned into a bigint", () => {
  const hostile = '{"s":"\\u0000big:123","n":12345678901234567}';
  assert.equal(tagBigIntegers(hostile), null);
  for (const native of [true, false]) {
    const { value } = parseJsonExact(hostile, native);
    assert.equal((value as { s: string }).s, "\u0000big:123", "the string is returned as it came");
  }
  const r = parseJsonExact(hostile, false); // no tagging possible: exact if the runtime has source text, else counted
  const n = (r.value as { n: bigint | number }).n;
  assert.ok(n === 12345678901234567n || r.unsafe === 1, "the big number is either exact or counted, never silently rounded");
});

test("scanner: invalid JSON still throws", () => {
  assert.throws(() => parseJsonExact("{nope", false), SyntaxError);
  assert.throws(() => parseJsonExact('{"a":12345678901234567,}', false), SyntaxError);
});

test("this runtime's native support is detected", () => {
  assert.equal(typeof NATIVE_SOURCE, "boolean");
  assert.deepEqual(parseJsonExact("[20123456789016666]").value, [20123456789016666n]);
});
