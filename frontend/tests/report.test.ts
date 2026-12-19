import { test } from "node:test";
import assert from "node:assert/strict";
import { BOM, cellText, decimal, guardFormula, num, quoteField, toCsv } from "../lib/csv.ts";
import {
  basisPoints, buildReport, exportBlocker, isPartial, makeExport, percentText, rupeeText,
  type BatchRow, type NodeRow, type PaymentRow, type ReportInput,
} from "../lib/report.ts";

const META = { dataAt: "2026-12-19T10:00:00.000Z", exportedAt: "2026-12-19T10:01:02.345Z" };
const pay = (status: string, amount_minor: number, reversed = false): PaymentRow => ({ status, amount_minor, reversed });
const node = (o: Partial<NodeRow> & { bank_code: string }): NodeRow => ({
  name: `Bank ${o.bank_code}`, status: "ACTIVE", has_account: true, available_balance_minor: 0, open_outgoing_count: 0,
  open_outgoing_minor: 0, open_incoming_minor: 0, insufficient_liquidity: false, ...o,
});
const input = (o: Partial<ReportInput> = {}): ReportInput => ({
  payments: { rows: [pay("SETTLED", 150050), pay("SETTLED", 20000, true), pay("QUEUED", 5000), pay("REJECTED", 700)], truncated: false },
  batches: { rows: [{ status: "COMPLETED", payment_count: 2, total_amount_minor: 170050 }, { status: "FAILED", payment_count: 1, total_amount_minor: 5000 }], truncated: false },
  nodes: { rows: [node({ bank_code: "BNKB", available_balance_minor: 1000, open_outgoing_count: 2, open_outgoing_minor: 4500, open_incoming_minor: 100, insufficient_liquidity: true }), node({ bank_code: "BNKA", available_balance_minor: 9000 })], truncated: false },
  ...o,
});
const lines = (text: string) => text.replace(BOM, "").split("\r\n").slice(0, -1);

// ---- csv.ts ----

test("RFC 4180 quoting: commas, quotes and line breaks", () => {
  assert.equal(quoteField("plain"), "plain");
  assert.equal(quoteField("a,b"), '"a,b"');
  assert.equal(quoteField('say "hi"'), '"say ""hi"""');
  assert.equal(quoteField("two\nlines"), '"two\nlines"');
  assert.equal(quoteField("cr\rhere"), '"cr\rhere"');
  assert.equal(quoteField(""), "");
});

test("records end with CRLF and every record has the same number of fields", () => {
  const text = toCsv([["a", "b", "c"], ["only"], [], [num(1), "x,y", decimal("2.50")]]);
  assert.equal(text, 'a,b,c\r\nonly,,\r\n,,\r\n1,"x,y",2.50\r\n');
  for (const l of text.split("\r\n").slice(0, -1)) assert.equal(l.split(",").length - (l.includes('"x,y"') ? 1 : 0), 3);
});

test("formula guard: text that a spreadsheet could run is neutralised", () => {
  for (const bad of ["=1+1", "+SUM(A1)", "-2+3", "@SUM(A1)", "\t=1", "\r=1", "\n=1", "=cmd|' /C calc'!A0", "  =1+1"]) {
    assert.ok(guardFormula(bad).startsWith("'"), JSON.stringify(bad));
  }
  for (const fine of ["BNKA", "Simulated Bank", "a=b", "1+1", "x-y", "", "₹5", "(=1)"]) assert.equal(guardFormula(fine), fine);
  // The guard runs before quoting, so a guarded cell that needs quotes gets both.
  assert.equal(cellText("=A1,B1"), `"'=A1,B1"`);
});

test("number cells are written raw (a negative amount stays a number); text that looks like one is still guarded", () => {
  assert.equal(cellText(num(-500)), "-500");
  assert.equal(cellText(num(10n ** 20n)), "100000000000000000000");
  assert.equal(cellText(decimal("-0.07")), "-0.07");
  assert.equal(cellText("-500"), "'-500"); // a string from the server, not one of ours
  assert.throws(() => num(1.5), RangeError);
  assert.throws(() => num(Number.MAX_SAFE_INTEGER + 1), RangeError);
  assert.throws(() => decimal("=1+1"), RangeError);
  assert.throws(() => decimal("1e5"), RangeError);
  assert.throws(() => decimal("1,000.00"), RangeError);
});

// ---- exact money ----

test("rupee text and percentages are exact integer maths", () => {
  assert.equal(rupeeText(150050n), "1500.50");
  assert.equal(rupeeText(5n), "0.05");
  assert.equal(rupeeText(0n), "0.00");
  assert.equal(rupeeText(-7n), "-0.07");
  assert.equal(rupeeText(10n ** 18n + 1n), "10000000000000000.01");
  assert.equal(basisPoints(1, 3), 3333);
  assert.equal(basisPoints(2, 3), 6667);
  assert.equal(basisPoints(1, 8), 1250);
  assert.equal(basisPoints(0, 0), 0);
  assert.equal(basisPoints(5n * 10n ** 17n, 10n ** 18n), 5000);
  assert.equal(percentText(8333), "83.33");
  assert.equal(percentText(5), "0.05");
  assert.equal(percentText(10000), "100.00");
});

test("sums use BigInt: values above 2^53 stay exact", () => {
  const big = 10 ** 15; // the API's largest single amount
  const r = buildReport(input({ payments: { rows: Array.from({ length: 1000 }, () => pay("QUEUED", big)), truncated: false } }));
  assert.equal(r.status!.amount, 10n ** 18n);
  const mixed = buildReport(input({ payments: { rows: [...Array.from({ length: 1000 }, () => pay("QUEUED", big)), pay("QUEUED", 1)], truncated: false } }));
  assert.equal(mixed.status!.amount, 10n ** 18n + 1n);
  assert.equal(Number(10n ** 18n + 1n), 1e18); // a float cannot hold that extra 1; the BigInt sum does
  assert.ok(makeExport(mixed, "status", META).ok);
  const text = (makeExport(mixed, "status", META) as { text: string }).text;
  assert.match(text, /QUEUED,1001,100\.00,1000000000000000001,10000000000000000\.01,/);
});

// ---- the model ----

test("settlement summary: gross, reversed and net settled, rejected and batches", () => {
  const s = buildReport(input()).settlement!;
  assert.equal(s.payments, 4);
  assert.equal(s.amount, 175750n);
  assert.equal(s.settledAmount, 170050n);
  assert.equal(s.reversedAmount, 20000n);
  assert.equal(s.netSettledAmount, 150050n);
  assert.equal(s.netSettledCount, 1);
  assert.equal(s.rejectedAmount, 700n);
  assert.equal(s.settledBp, 5000);
  const b = Object.fromEntries(s.batches!.map((l) => [l.status, l]));
  assert.equal(b.COMPLETED.batches, 1);
  assert.equal(b.COMPLETED.amount, 170050n);
  assert.equal(b.CANCELLED.batches, 0);
  assert.deepEqual(s.batches!.map((l) => l.status), ["COMPLETED", "FAILED", "CANCELLED", "RUNNING", "CALCULATED", "CREATED"]);
});

test("payment status summary: ordered, with shares and totals that add up", () => {
  const s = buildReport(input()).status!;
  assert.deepEqual(s.lines.map((l) => l.status), ["SETTLED", "QUEUED", "REJECTED"]);
  assert.equal(s.lines[0].count, 2);
  assert.equal(s.lines[0].countBp, 5000);
  assert.equal(s.lines[0].reversedCount, 1);
  assert.equal(s.lines.reduce((n, l) => n + l.count, 0), s.count);
  assert.equal(s.lines.reduce((n, l) => n + l.amount, 0n), s.amount);
  const odd = buildReport(input({ payments: { rows: [pay("ZZ_NEW", 1), pay("SETTLED", 1)], truncated: false } })).status!;
  assert.deepEqual(odd.lines.map((l) => l.status), ["SETTLED", "ZZ_NEW"]); // an unknown status is kept, after the known ones
});

test("liquidity: sorted by bank code, shortfall is open outgoing less available and never below zero", () => {
  const l = buildReport(input()).liquidity!;
  assert.deepEqual(l.lines.map((x) => x.bankCode), ["BNKA", "BNKB"]);
  assert.equal(l.lines[0].shortfall, 0n);
  assert.equal(l.lines[1].shortfall, 3500n);
  assert.equal(l.shortfall, 3500n);
  assert.equal(l.available, 10000n);
  assert.equal(l.shortCount, 1);
});

test("an empty system still produces valid, honest files", () => {
  const r = buildReport({ payments: { rows: [], truncated: false }, batches: { rows: [], truncated: false }, nodes: { rows: [], truncated: false } });
  assert.equal(r.status!.count, 0);
  assert.equal(r.settlement!.settledBp, 0);
  const empty = makeExport(r, "status", META);
  assert.ok(empty.ok);
  assert.ok(lines(empty.text).includes("TOTAL,0,0.00,0,0.00,0.00,0,0,0.00"), "an empty report does not claim 100%");
  const f = makeExport(r, "all", META);
  assert.ok(f.ok);
  assert.match(f.text, /^﻿Settlement summary,/);
});

// ---- truncation and unavailable data ----

test("paging cut-off is reported in the model, the file name and the file", () => {
  const cut = buildReport(input({ payments: { rows: [pay("SETTLED", 100)], truncated: true } }));
  assert.match(cut.warnings.status[0], /^PARTIAL DATA: only the first 1 payments/);
  assert.deepEqual(cut.warnings.liquidity, []);
  assert.equal(isPartial(cut, "status"), true);
  assert.equal(isPartial(cut, "liquidity"), false);
  assert.equal(isPartial(cut, "all"), true);
  const f = makeExport(cut, "status", META);
  assert.ok(f.ok);
  assert.ok(f.partial);
  assert.match(f.filename, /-partial\.csv$/);
  assert.ok(parse(f.text.replace(BOM, "")).some((x) => x[0].startsWith("PARTIAL DATA: only the first 1 payments")), "the warning is a record in the file");
  const ok = makeExport(buildReport(input()), "status", META);
  assert.ok(ok.ok);
  assert.ok(!ok.partial);
  assert.ok(!/partial|PARTIAL/.test(ok.text + ok.filename));
  // The liquidity file is complete even when the payments were cut off.
  const liq = makeExport(cut, "liquidity", META);
  assert.ok(liq.ok && !liq.partial && !/partial/.test(liq.filename));
});

test("a cut-off or missing batch list makes the settlement file partial", () => {
  const cut = buildReport(input({ batches: { rows: [], truncated: true } }));
  assert.match(cut.warnings.settlement[0], /batches were read/);
  assert.equal(cut.warnings.status.length, 0);
  const none = buildReport(input({ batches: null }));
  assert.equal(none.settlement!.batches, null);
  assert.match(none.warnings.settlement[0], /batch list could not be read/);
  const f = makeExport(none, "settlement", META);
  assert.ok(f.ok && f.partial);
  assert.ok(!f.text.includes("Batches,"));
});

test("a file is refused, with a reason, when its data could not be read", () => {
  const r = buildReport(input({ nodes: null }));
  assert.equal(exportBlocker(r, "status"), null);
  assert.match(exportBlocker(r, "liquidity")!, /bank liquidity data could not be read/);
  assert.match(exportBlocker(r, "all")!, /bank liquidity data/);
  const gone = buildReport(input({ payments: null }));
  assert.match(exportBlocker(gone, "settlement")!, /payment data/);
  assert.match(exportBlocker(gone, "all")!, /payment and bank liquidity|payment data/);
  assert.deepEqual(makeExport(r, "liquidity", META), { ok: false, reason: exportBlocker(r, "liquidity")! });
});

// ---- the files ----

test("settlement CSV: header, amounts as paise and rupees, footer with timestamps and 'simulated'", () => {
  const f = makeExport(buildReport(input()), "settlement", META);
  assert.ok(f.ok);
  assert.equal(f.filename, "tracelane-settlement-summary-20261219T100102Z.csv");
  assert.ok(f.text.startsWith(BOM));
  const l = lines(f.text);
  assert.equal(l[0], "group,item,count,unit,amount_minor,amount_rupees");
  assert.ok(l.includes("Payments,Settled (gross),2,payments,170050,1700.50"));
  assert.ok(l.includes("Payments,Net settled (settled less reversed),1,payments,150050,1500.50"));
  assert.ok(l.includes("Batches,COMPLETED,1,batches,170050,1700.50"));
  assert.ok(l.includes("Batches,CREATED,0,batches,0,0.00"));
  assert.ok(l.some((x) => x.startsWith("Simulated data.")));
  assert.ok(l.some((x) => x === "Data read from the API at 2026-12-19T10:00:00.000Z,,,,,"));
  assert.ok(l.some((x) => x === "File made at 2026-12-19T10:01:02.345Z,,,,,"));
  assert.equal(new Set(parse(f.text.replace(BOM, "")).map((x) => x.length)).size, 1, "every record has the same number of fields");
});

test("status CSV: shares, reversed columns, TOTAL row", () => {
  const f = makeExport(buildReport(input()), "status", META);
  assert.ok(f.ok);
  const l = lines(f.text);
  assert.equal(l[0], "status,payments,share_of_payments_percent,amount_minor,amount_rupees,share_of_value_percent,reversed_payments,reversed_amount_minor,reversed_amount_rupees");
  assert.equal(l[1], "SETTLED,2,50.00,170050,1700.50,96.76,1,20000,200.00");
  assert.equal(l[3], "REJECTED,1,25.00,700,7.00,0.40,0,0,0.00");
  assert.equal(l[4], "TOTAL,4,100.00,175750,1757.50,100.00,1,20000,200.00");
});

test("liquidity CSV: one row per bank, both amount forms, TOTAL row", () => {
  const f = makeExport(buildReport(input()), "liquidity", META);
  assert.ok(f.ok);
  const l = lines(f.text);
  assert.equal(l[1], "BNKA,Bank BNKA,ACTIVE,true,9000,90.00,0,0,0.00,0,0.00,0,0.00,false");
  assert.equal(l[2], "BNKB,Bank BNKB,ACTIVE,true,1000,10.00,2,4500,45.00,100,1.00,3500,35.00,true");
  assert.equal(l[3], "TOTAL,,,,10000,100.00,2,4500,45.00,100,1.00,3500,35.00,1 banks");
});

test("hostile text from the server cannot become a formula, or break a row", () => {
  const r = buildReport(input({ nodes: { rows: [node({ bank_code: "EVIL", name: '=HYPERLINK("http://x","y"),"x"\r\n+1' }), node({ bank_code: "@SUM", name: "-1+1" })], truncated: false } }));
  const f = makeExport(r, "liquidity", META);
  assert.ok(f.ok);
  const body = f.text.replace(BOM, "");
  assert.ok(body.includes(`"'=HYPERLINK(""http://x"",""y""),""x""\r\n+1"`), "name is guarded, quoted, quotes doubled");
  assert.ok(body.includes("\r\n'@SUM,'-1+1,"));
  // Parsing the file back with a small RFC 4180 reader gives the same number of fields in every record.
  const records = parse(body);
  const widths = new Set(records.map((x) => x.length));
  assert.equal(widths.size, 1, `field counts: ${[...widths]}`);
  const evil = records.find((x) => x[0] === "EVIL")!;
  assert.equal(evil[1], `'=HYPERLINK("http://x","y"),"x"\r\n+1`);
});

test("'all three' is one file with three blocks of equal width, each titled", () => {
  const f = makeExport(buildReport(input()), "all", META);
  assert.ok(f.ok);
  assert.equal(f.filename, "tracelane-report-all-20261219T100102Z.csv");
  const records = parse(f.text.replace(BOM, ""));
  assert.equal(new Set(records.map((x) => x.length)).size, 1);
  const first = (t: string) => records.findIndex((x) => x[0] === t);
  const [a, b, c] = [first("Settlement summary"), first("Payment status"), first("Bank liquidity")];
  assert.ok(a === 0 && b > a && c > b);
  assert.equal(records[a + 1][0], "group");
  assert.equal(records[b + 1][0], "status");
  assert.equal(records[c + 1][0], "bank_code");
  assert.ok(records.every((x) => x.length === records[0].length));
  assert.equal(records.filter((x) => x[0].startsWith("Simulated data.")).length, 1, "one footer for the whole file");
});

test("'all three' carries the cut-off warning once, even when two sections share it", () => {
  const cut = buildReport(input({ payments: { rows: [pay("SETTLED", 1)], truncated: true } }));
  const f = makeExport(cut, "all", META);
  assert.ok(f.ok && f.partial);
  assert.match(f.filename, /-partial\.csv$/);
  assert.equal(parse(f.text.replace(BOM, "")).filter((x) => x[0].startsWith("PARTIAL DATA")).length, 1);
});

test("the batch rows in the type match what the API returns", () => {
  const b: BatchRow = { status: "COMPLETED", payment_count: 1, total_amount_minor: 1 };
  assert.equal(b.status, "COMPLETED");
});

/** A small RFC 4180 reader, written separately from the writer so the test is not circular. */
function parse(text: string): string[][] {
  const rows: string[][] = [];
  let row: string[] = [], field = "", quoted = false;
  for (let i = 0; i < text.length; i++) {
    const ch = text[i];
    if (quoted) {
      if (ch === '"' && text[i + 1] === '"') { field += '"'; i++; }
      else if (ch === '"') quoted = false;
      else field += ch;
    } else if (ch === '"') quoted = true;
    else if (ch === ",") { row.push(field); field = ""; }
    else if (ch === "\r" && text[i + 1] === "\n") { row.push(field); rows.push(row); row = []; field = ""; i++; }
    else field += ch;
  }
  assert.equal(field + row.length, "0", "the file ends with a record terminator");
  return rows;
}

// ---- amounts above 2^53 paise ----

test("bigint amounts (integers above 2^53 from the API) are summed and written exactly", () => {
  const r = buildReport(input({
    payments: { rows: [pay("QUEUED", 5), { status: "QUEUED", amount_minor: 20123456789016666n, reversed: false }], truncated: false },
    nodes: { rows: [node({ bank_code: "BNKA", available_balance_minor: 102000, open_incoming_minor: 20123456789016666n, open_outgoing_minor: 20123456789016667n })], truncated: false },
  }));
  assert.equal(r.status!.amount, 20123456789016671n);
  const liq = makeExport(r, "liquidity", META);
  assert.ok(liq.ok);
  assert.ok(lines(liq.text).includes("BNKA,Bank BNKA,ACTIVE,true,102000,1020.00,0,20123456789016667,201234567890166.67,20123456789016666,201234567890166.66,20123456788914667,201234567889146.67,false"));
  assert.ok(lines((makeExport(r, "status", META) as { text: string }).text).some((l) => l.startsWith("TOTAL,2,100.00,20123456789016671,201234567890166.71")));
});

test("values a browser could not read exactly are reported, per section, and make the file partial", () => {
  const r = buildReport(input({ payments: { rows: [pay("SETTLED", 1)], truncated: false, unsafe: 2 }, nodes: { rows: [node({ bank_code: "BNKA" })], truncated: false, unsafe: 1 } }));
  assert.match(r.warnings.status[0], /^PARTIAL DATA: 2 payment amounts are above 2\^53 paise/);
  assert.match(r.warnings.liquidity[0], /1 bank amounts/);
  assert.equal(isPartial(r, "liquidity"), true);
  assert.equal(isPartial(buildReport(input()), "all"), false);
  const f = makeExport(r, "status", META);
  assert.ok(f.ok && f.partial && /-partial\.csv$/.test(f.filename));
});
