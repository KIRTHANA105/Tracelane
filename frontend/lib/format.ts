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
