// Money is integer minor units (paise). Exact formatting uses integer arithmetic only.
export function formatMinor(minor: number): string {
  const abs = Math.abs(Math.trunc(minor));
  const whole = Math.floor(abs / 100);
  const frac = String(abs % 100).padStart(2, "0");
  return `${minor < 0 ? "-" : ""}₹${whole.toLocaleString("en-IN")}.${frac}`;
}

/** Compact form for chart labels: ₹1.2L, ₹3.4Cr (Indian units). Display only, never fed back into calculations. */
export function formatMinorShort(minor: number): string {
  const rupees = Math.abs(minor) / 100;
  const sign = minor < 0 ? "-" : "";
  if (rupees >= 1e7) return `${sign}₹${(rupees / 1e7).toFixed(1)}Cr`;
  if (rupees >= 1e5) return `${sign}₹${(rupees / 1e5).toFixed(1)}L`;
  if (rupees >= 1e3) return `${sign}₹${(rupees / 1e3).toFixed(1)}K`;
  return `${sign}₹${Math.round(rupees)}`;
}

export function formatWhen(iso: string): string {
  const d = new Date(iso);
  return d.toLocaleString("en-IN", { day: "2-digit", month: "short", hour: "2-digit", minute: "2-digit" });
}

// ---- Exact, bigint-safe functions (added beside formatMinor, which is unchanged) ----

/** Sum of minor-unit amounts without ever passing through a float or exceeding 2^53 silently. */
export function sumMinor(values: Iterable<number | bigint>): bigint {
  let total = 0n;
  for (const v of values) {
    if (typeof v === "bigint") total += v;
    else if (Number.isSafeInteger(v)) total += BigInt(v);
    else throw new RangeError(`amount ${v} is not a safe integer number of minor units`);
  }
  return total;
}

/** Like formatMinor, for sums and differences that may be larger than 2^53. */
export function formatMinorBig(minor: bigint | number): string {
  const v = typeof minor === "bigint" ? minor : sumMinor([minor]);
  const neg = v < 0n;
  const abs = neg ? -v : v;
  const frac = String(abs % 100n).padStart(2, "0");
  return `${neg ? "-" : ""}₹${(abs / 100n).toLocaleString("en-IN")}.${frac}`;
}

/** Basis points as a percentage with two decimals, integer arithmetic only: 8333 -> "83.33%". */
export function formatBasisPoints(bp: number | null): string {
  if (bp === null || !Number.isSafeInteger(bp)) return "—";
  return `${Math.floor(bp / 100)}.${String(bp % 100).padStart(2, "0")}%`;
}
