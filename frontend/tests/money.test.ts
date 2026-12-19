import { test } from "node:test";
import assert from "node:assert/strict";
import { parseRupees, minorToRupeesText, MAX_MINOR } from "../lib/money.ts";
import { formatMinor, formatMinorBig, sumMinor, formatBasisPoints } from "../lib/format.ts";

const minor = (s: string) => { const r = parseRupees(s); assert.ok(r.ok, `${s}: ${r.ok ? "" : r.error}`); return r.minor; };

test("rupees become integer paise without float maths", () => {
  assert.equal(minor("1"), 100);
  assert.equal(minor("1500"), 150000);
  assert.equal(minor("1,500.50"), 150050);
  assert.equal(minor("12,34,567.8"), 123456780);
  assert.equal(minor("₹ 0.07"), 7);
  assert.equal(minor("0.1"), 10);
  // The classic float trap: 19.99 * 100 === 1998.9999999999998 in IEEE doubles.
  assert.equal(minor("19.99"), 1999);
  assert.equal(minor("1.15"), 115);
  assert.equal(minor("10000000000000"), MAX_MINOR);
});

test("bad money input is refused with a reason", () => {
  for (const bad of ["", "  ", "abc", "1.234", "1e3", "-5", "0", "0.00", ".5", "5.", "1,2", "1..2", "1.2.3", "10000000000000.01", "99999999999999999999"]) {
    const r = parseRupees(bad);
    assert.equal(r.ok, false, `"${bad}" should be refused`);
    if (!r.ok) assert.ok(r.error.length > 5);
  }
  const r = parseRupees("1.234");
  assert.equal(!r.ok && /two decimal/.test(r.error), true);
});

test("minorToRupeesText is exact", () => {
  assert.equal(minorToRupeesText(123450), "1234.50");
  assert.equal(minorToRupeesText(5), "0.05");
  assert.throws(() => minorToRupeesText(-1));
  assert.throws(() => minorToRupeesText(1.5));
});

test("formatMinor keeps its behaviour", () => {
  assert.equal(formatMinor(0), "₹0.00");
  assert.equal(formatMinor(123456), "₹1,234.56");
  assert.equal(formatMinor(-5), "-₹0.05");
  assert.equal(formatMinor(10000000), "₹1,00,000.00");
});

test("bigint-safe sums and formatting agree with formatMinor and survive 2^53", () => {
  assert.equal(formatMinorBig(123456), formatMinor(123456));
  assert.equal(formatMinorBig(-5), formatMinor(-5));
  const nine = Array(10).fill(MAX_MINOR); // ten payments of the maximum amount: 10^16 > 2^53
  assert.equal(sumMinor(nine), 10_000_000_000_000_000n);
  const digits = (t: string) => t.replace(/[₹,]/g, "");
  assert.equal(digits(formatMinorBig(sumMinor(nine))), "100000000000000.00"); // 10^16 paise = 10^14 rupees
  assert.equal(formatMinorBig(12345678901n), "₹12,34,56,789.01"); // Indian grouping
  assert.equal(sumMinor([MAX_MINOR, 1, 1]), 1_000_000_000_000_002n);
  // 2^53 - 1 plus 2 is 2^53 + 1, which a float cannot represent; the bigint sum is exact.
  assert.equal(sumMinor([9007199254740991n, 2n]), 9007199254740993n);
  assert.equal(digits(formatMinorBig(sumMinor([9007199254740991n, 2n]))), "90071992547409.93");
  assert.throws(() => sumMinor([0.5]));
  assert.throws(() => sumMinor([2 ** 53]));
});

test("basis points use integer maths", () => {
  assert.equal(formatBasisPoints(8333), "83.33%");
  assert.equal(formatBasisPoints(10000), "100.00%");
  assert.equal(formatBasisPoints(5), "0.05%");
  assert.equal(formatBasisPoints(null), "—");
});
