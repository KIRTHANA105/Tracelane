// The Reports page model and its CSV exports. Pure functions, unit-tested; no React, no DOM, no clock.
//
// Money is summed with BigInt only (a thousand payments of 10^15 paise already pass 2^53) and shown or written from
// integers: no float is ever multiplied, divided or rounded. Percentages are basis points computed by integer division.

import { BOM, decimal, num, toCsv, type Cell } from "./csv.ts";

// ---- Input rows (the fields of the API responses the report reads) ----

/** An amount in paise. A bigint where the API sent an integer above 2^53 (see jsonexact.ts); otherwise a safe integer. */
export type Minor = number | bigint;

export type PaymentRow = { status: string; amount_minor: Minor; reversed: boolean };
export type BatchRow = { status: string; payment_count: number; total_amount_minor: Minor };
export type NodeRow = {
  bank_code: string;
  name: string;
  status: string;
  has_account: boolean;
  available_balance_minor: Minor;
  open_outgoing_count: number;
  open_outgoing_minor: Minor;
  open_incoming_minor: Minor;
  insufficient_liquidity: boolean;
};

/**
 * A list read from the API. `truncated`: paging stopped at its page limit with more still on the server.
 * `unsafe`: how many integers above 2^53 this browser could not read exactly (0 or absent when all were exact).
 */
export type Source<T> = { rows: readonly T[]; truncated: boolean; unsafe?: number };
export type ReportInput = { payments: Source<PaymentRow> | null; batches: Source<BatchRow> | null; nodes: Source<NodeRow> | null };

const big = (v: Minor): bigint => (typeof v === "bigint" ? v : BigInt(v));
const sumMinor = (values: Iterable<Minor>): bigint => { let s = 0n; for (const v of values) s += big(v); return s; };

// ---- Small exact helpers ----

/** Basis points of part/whole, rounded half up, from integers: 1/3 -> 3333. 0 when whole is 0. */
export function basisPoints(part: bigint | number, whole: bigint | number): number {
  const p = BigInt(part), w = BigInt(whole);
  if (w === 0n) return 0;
  return Number((p * 20000n + w) / (2n * w));
}

/** Basis points as a plain decimal for a spreadsheet: 8333 -> "83.33" (no % sign, so it stays a number). */
export function percentText(bp: number): string {
  return `${Math.floor(bp / 100)}.${String(bp % 100).padStart(2, "0")}`;
}

/** Paise as a plain rupee decimal with no grouping: 150050n -> "1500.50", -7n -> "-0.07". */
export function rupeeText(minor: bigint): string {
  const neg = minor < 0n;
  const abs = neg ? -minor : minor;
  return `${neg ? "-" : ""}${abs / 100n}.${String(abs % 100n).padStart(2, "0")}`;
}

// ---- The model ----

export const STATUS_ORDER = ["SETTLED", "QUEUED", "DELAYED", "HELD", "VALIDATED", "REJECTED"] as const;
export const BATCH_ORDER = ["COMPLETED", "FAILED", "CANCELLED", "RUNNING", "CALCULATED", "CREATED"] as const;

export type StatusLine = { status: string; count: number; amount: bigint; reversedCount: number; reversedAmount: bigint; countBp: number; amountBp: number };
export type StatusSection = { lines: StatusLine[]; count: number; amount: bigint; reversedCount: number; reversedAmount: bigint };

export type BatchLine = { status: string; batches: number; payments: number; amount: bigint };
export type SettlementSection = {
  payments: number; amount: bigint;
  settledCount: number; settledAmount: bigint;
  reversedCount: number; reversedAmount: bigint;
  netSettledCount: number; netSettledAmount: bigint; settledBp: number;
  rejectedCount: number; rejectedAmount: bigint;
  /** null when the batch list could not be read. */
  batches: BatchLine[] | null;
};

export type LiquidityLine = {
  bankCode: string; name: string; status: string; hasAccount: boolean;
  available: bigint; openOutCount: number; openOut: bigint; openIn: bigint; shortfall: bigint; short: boolean;
};
export type LiquiditySection = { lines: LiquidityLine[]; available: bigint; openOut: bigint; openIn: bigint; shortfall: bigint; shortCount: number };

export type Kind = "settlement" | "status" | "liquidity" | "all";
export type Report = {
  settlement: SettlementSection | null;
  status: StatusSection | null;
  liquidity: LiquiditySection | null;
  /** Per section: why its numbers may be incomplete. Empty when they are complete. */
  warnings: { settlement: string[]; status: string[]; liquidity: string[] };
  /** How many payments / batches were actually read (shown in warnings). */
  read: { payments: number; batches: number };
};

function statusRank(s: string, order: readonly string[]): number {
  const i = order.indexOf(s);
  return i === -1 ? order.length : i;
}

function byStatus(a: string, b: string, order: readonly string[]): number {
  return statusRank(a, order) - statusRank(b, order) || (a < b ? -1 : a > b ? 1 : 0);
}

function buildStatus(rows: readonly PaymentRow[]): StatusSection {
  const groups = new Map<string, PaymentRow[]>();
  for (const p of rows) groups.set(p.status, [...(groups.get(p.status) ?? []), p]);
  const count = rows.length;
  const amount = sumMinor(rows.map((p) => p.amount_minor));
  const lines = [...groups.keys()].sort((a, b) => byStatus(a, b, STATUS_ORDER)).map((status): StatusLine => {
    const list = groups.get(status)!;
    const reversed = list.filter((p) => p.reversed);
    const a = sumMinor(list.map((p) => p.amount_minor));
    return {
      status, count: list.length, amount: a,
      reversedCount: reversed.length, reversedAmount: sumMinor(reversed.map((p) => p.amount_minor)),
      countBp: basisPoints(list.length, count), amountBp: basisPoints(a, amount),
    };
  });
  const reversed = rows.filter((p) => p.reversed);
  return { lines, count, amount, reversedCount: reversed.length, reversedAmount: sumMinor(reversed.map((p) => p.amount_minor)) };
}

function buildSettlement(rows: readonly PaymentRow[], batches: readonly BatchRow[] | null): SettlementSection {
  const settled = rows.filter((p) => p.status === "SETTLED");
  const reversed = settled.filter((p) => p.reversed);
  const rejected = rows.filter((p) => p.status === "REJECTED");
  const settledAmount = sumMinor(settled.map((p) => p.amount_minor));
  const reversedAmount = sumMinor(reversed.map((p) => p.amount_minor));
  let lines: BatchLine[] | null = null;
  if (batches) {
    const names = [...new Set([...BATCH_ORDER, ...batches.map((b) => b.status)])].sort((a, b) => byStatus(a, b, BATCH_ORDER));
    lines = names.map((status) => {
      const list = batches.filter((b) => b.status === status);
      return { status, batches: list.length, payments: list.reduce((n, b) => n + b.payment_count, 0), amount: sumMinor(list.map((b) => b.total_amount_minor)) };
    });
  }
  return {
    payments: rows.length, amount: sumMinor(rows.map((p) => p.amount_minor)),
    settledCount: settled.length, settledAmount, reversedCount: reversed.length, reversedAmount,
    netSettledCount: settled.length - reversed.length, netSettledAmount: settledAmount - reversedAmount,
    settledBp: basisPoints(settled.length, rows.length),
    rejectedCount: rejected.length, rejectedAmount: sumMinor(rejected.map((p) => p.amount_minor)),
    batches: lines,
  };
}

function buildLiquidity(nodes: readonly NodeRow[]): LiquiditySection {
  const lines = [...nodes].sort((a, b) => (a.bank_code < b.bank_code ? -1 : a.bank_code > b.bank_code ? 1 : 0)).map((n): LiquidityLine => {
    const gap = big(n.open_outgoing_minor) - big(n.available_balance_minor);
    return {
      bankCode: n.bank_code, name: n.name, status: n.status, hasAccount: n.has_account,
      available: big(n.available_balance_minor), openOutCount: n.open_outgoing_count, openOut: big(n.open_outgoing_minor),
      openIn: big(n.open_incoming_minor), shortfall: gap > 0n ? gap : 0n, short: n.insufficient_liquidity,
    };
  });
  return {
    lines,
    available: lines.reduce((s, l) => s + l.available, 0n), openOut: lines.reduce((s, l) => s + l.openOut, 0n),
    openIn: lines.reduce((s, l) => s + l.openIn, 0n), shortfall: lines.reduce((s, l) => s + l.shortfall, 0n),
    shortCount: lines.filter((l) => l.short).length,
  };
}

export function buildReport(input: ReportInput): Report {
  const { payments, batches, nodes } = input;
  const paymentCut = payments?.truncated
    ? [`PARTIAL DATA: only the first ${payments.rows.length} payments were read before paging stopped at its page limit, so the counts and values here understate the real totals.`]
    : [];
  const batchWarn = !batches
    ? ["PARTIAL DATA: the batch list could not be read, so the batch rows are missing."]
    : batches.truncated
      ? [`PARTIAL DATA: only the first ${batches.rows.length} batches were read before paging stopped at its page limit, so the batch rows understate the real totals.`]
      : [];
  const inexact = (what: string, n: number | undefined) => (n ? [`PARTIAL DATA: ${n} ${what} amounts are above 2^53 paise (about 90 trillion rupees) and this browser could not read them exactly, so figures that include them may be off by a few paise.`] : []);
  const paymentInexact = inexact("payment", payments?.unsafe);
  const batchInexact = inexact("batch", batches?.unsafe);
  const nodeInexact = inexact("bank", nodes?.unsafe);
  return {
    settlement: payments ? buildSettlement(payments.rows, batches?.rows ?? null) : null,
    status: payments ? buildStatus(payments.rows) : null,
    liquidity: nodes ? buildLiquidity(nodes.rows) : null,
    warnings: {
      settlement: payments ? [...paymentCut, ...paymentInexact, ...batchWarn, ...batchInexact] : [],
      status: [...paymentCut, ...paymentInexact],
      liquidity: nodeInexact,
    },
    read: { payments: payments?.rows.length ?? 0, batches: batches?.rows.length ?? 0 },
  };
}

/** Whether a download of this kind has the data it needs, and if not, why. */
export function exportBlocker(report: Report, kind: Kind): string | null {
  const need = kind === "all" ? (["settlement", "status", "liquidity"] as const) : ([kind] as const);
  const missing = need.filter((k) => report[k] === null);
  if (missing.length === 0) return null;
  const names = missing.map((k) => (k === "liquidity" ? "bank liquidity" : "payment")).filter((v, i, a) => a.indexOf(v) === i);
  return `The ${names.join(" and ")} data could not be read, so this file cannot be made.`;
}

/** Whether the data behind a download is known to be incomplete. */
export function isPartial(report: Report, kind: Kind): boolean {
  const keys = kind === "all" ? (["settlement", "status", "liquidity"] as const) : ([kind] as const);
  return keys.some((k) => report.warnings[k].length > 0);
}

// ---- CSV ----

export type ExportMeta = {
  /** When the data was read from the API (ISO 8601, UTC). */
  dataAt: string;
  /** When the file was made (ISO 8601, UTC). */
  exportedAt: string;
};

const SIM = "Simulated data. Educational simulation only: no real banks and no real money.";
const AMOUNTS = "Amounts: *_minor columns are integer paise (100 paise = 1 rupee). *_rupees columns are the same amounts as plain decimals.";

const money = (v: bigint): Cell[] => [num(v), decimal(rupeeText(v))];

function settlementRows(s: SettlementSection): Cell[][] {
  const rows: Cell[][] = [["group", "item", "count", "unit", "amount_minor", "amount_rupees"]];
  const p = (item: string, count: number, amount: bigint) => rows.push(["Payments", item, num(count), "payments", ...money(amount)]);
  p("All payments read", s.payments, s.amount);
  p("Settled (gross)", s.settledCount, s.settledAmount);
  p("Settled, then reversed", s.reversedCount, s.reversedAmount);
  p("Net settled (settled less reversed)", s.netSettledCount, s.netSettledAmount);
  p("Rejected", s.rejectedCount, s.rejectedAmount);
  for (const b of s.batches ?? []) rows.push(["Batches", b.status, num(b.batches), "batches", ...money(b.amount)]);
  return rows;
}

function statusRows(s: StatusSection): Cell[][] {
  const rows: Cell[][] = [["status", "payments", "share_of_payments_percent", "amount_minor", "amount_rupees", "share_of_value_percent", "reversed_payments", "reversed_amount_minor", "reversed_amount_rupees"]];
  for (const l of s.lines) rows.push([l.status, num(l.count), decimal(percentText(l.countBp)), ...money(l.amount), decimal(percentText(l.amountBp)), num(l.reversedCount), ...money(l.reversedAmount)]);
  rows.push(["TOTAL", num(s.count), decimal(percentText(basisPoints(s.count, s.count))), ...money(s.amount), decimal(percentText(basisPoints(s.amount, s.amount))), num(s.reversedCount), ...money(s.reversedAmount)]);
  return rows;
}

function liquidityRows(s: LiquiditySection): Cell[][] {
  const rows: Cell[][] = [["bank_code", "bank_name", "bank_status", "has_account", "available_minor", "available_rupees", "open_outgoing_payments", "open_outgoing_minor", "open_outgoing_rupees", "open_incoming_minor", "open_incoming_rupees", "shortfall_minor", "shortfall_rupees", "short_of_liquidity"]];
  for (const l of s.lines) rows.push([l.bankCode, l.name, l.status, String(l.hasAccount), ...money(l.available), num(l.openOutCount), ...money(l.openOut), ...money(l.openIn), ...money(l.shortfall), String(l.short)]);
  rows.push(["TOTAL", "", "", "", ...money(s.available), num(s.lines.reduce((n, l) => n + l.openOutCount, 0)), ...money(s.openOut), ...money(s.openIn), ...money(s.shortfall), `${s.shortCount} banks`]);
  return rows;
}

function footer(meta: ExportMeta, warnings: string[], notes: string[]): Cell[][] {
  return [
    [], [SIM], [`Data read from the API at ${meta.dataAt}`], [`File made at ${meta.exportedAt}`], [AMOUNTS],
    ...notes.map((n): Cell[] => [n]),
    ...warnings.map((w): Cell[] => [w]),
  ];
}

const NOTE_BATCH = "Batch amounts are the total value of the payments placed in those batches. They are not the amount that settled.";
const NOTE_TOTAL = "TOTAL rows add up the rows above them, so leave them out if you sum a column yourself.";
const NOTE_NET = "Liquidity is the balance and open payments at the time the data was read. Shortfall = open outgoing less available, never below 0.";

export type ExportFile = { filename: string; text: string; rows: number; partial: boolean };
export type ExportResult = ({ ok: true } & ExportFile) | { ok: false; reason: string };

const NAMES: Record<Kind, string> = { settlement: "settlement-summary", status: "payment-status", liquidity: "bank-liquidity", all: "report-all" };

/** The file for one download button: name, text (with BOM) and how many rows it has. */
export function makeExport(report: Report, kind: Kind, meta: ExportMeta): ExportResult {
  const blocked = exportBlocker(report, kind);
  if (blocked) return { ok: false, reason: blocked };
  const partial = isPartial(report, kind);
  const sections: { title: string; rows: Cell[][]; warnings: string[]; notes: string[] }[] = [];
  if ((kind === "settlement" || kind === "all") && report.settlement) sections.push({ title: "Settlement summary", rows: settlementRows(report.settlement), warnings: report.warnings.settlement, notes: [NOTE_BATCH] });
  if ((kind === "status" || kind === "all") && report.status) sections.push({ title: "Payment status", rows: statusRows(report.status), warnings: report.warnings.status, notes: [NOTE_TOTAL] });
  if ((kind === "liquidity" || kind === "all") && report.liquidity) sections.push({ title: "Bank liquidity", rows: liquidityRows(report.liquidity), warnings: report.warnings.liquidity, notes: [NOTE_TOTAL, NOTE_NET] });

  let rows: Cell[][];
  if (kind === "all") {
    // One file, three blocks. Every block starts with its title and header row; short rows are padded to one width.
    rows = sections.flatMap((s, i) => [...(i > 0 ? [[] as Cell[]] : []), [s.title], ...s.rows]);
  } else {
    rows = sections[0].rows;
  }
  const warnings = [...new Set(sections.flatMap((s) => s.warnings))];
  const notes = [...new Set(sections.flatMap((s) => s.notes))];
  rows = [...rows, ...footer(meta, warnings, notes)];

  const stamp = meta.exportedAt.replace(/\.\d+/, "").replace(/[-:]/g, "");
  return {
    ok: true,
    filename: `tracelane-${NAMES[kind]}-${stamp}${partial ? "-partial" : ""}.csv`,
    text: BOM + toCsv(rows),
    rows: rows.length,
    partial,
  };
}
