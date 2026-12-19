// Money typed by a person is in rupees; the API takes integer paise. This conversion uses string and
// BigInt arithmetic only: no parseFloat, no multiplication of a float by 100.

export const MAX_MINOR = 1_000_000_000_000_000; // the API's upper bound for one amount (10^15 paise)

export type ParsedMoney = { ok: true; minor: number } | { ok: false; error: string };

// Plain digits, or digits grouped with commas the Western (1,234,567) or Indian (12,34,567) way.
const WHOLE = /^(\d+|\d{1,3}(,\d{2,3})+)$/;

/** "1,234.5" -> 123450 paise. At most two decimals; 0.01 to 10,000,000,000,000.00 rupees. */
export function parseRupees(input: string): ParsedMoney {
  const text = input.trim().replace(/^₹\s*/, "");
  if (text === "") return { ok: false, error: "Enter an amount in rupees." };
  const [whole, frac = "", ...rest] = text.split(".");
  if (rest.length > 0 || !WHOLE.test(whole) || (text.includes(".") && !/^\d{1,2}$/.test(frac))) {
    return { ok: false, error: frac.length > 2 && /^\d+$/.test(frac) ? "Use at most two decimal places (paise)." : "Enter an amount like 1500 or 1,500.50." };
  }
  const paise = BigInt(whole.replaceAll(",", "")) * 100n + BigInt(frac.padEnd(2, "0") || "0");
  if (paise < 1n) return { ok: false, error: "The amount must be at least ₹0.01." };
  if (paise > BigInt(MAX_MINOR)) return { ok: false, error: "The amount must not exceed ₹10,000,000,000,000.00." };
  return { ok: true, minor: Number(paise) }; // at most 10^15 < 2^53: exact
}

/** Integer paise as plain rupees for an input box: 123450 -> "1234.50". */
export function minorToRupeesText(minor: number): string {
  if (!Number.isSafeInteger(minor) || minor < 0) throw new RangeError("minor must be a non-negative safe integer");
  return `${Math.floor(minor / 100)}.${String(minor % 100).padStart(2, "0")}`;
}
