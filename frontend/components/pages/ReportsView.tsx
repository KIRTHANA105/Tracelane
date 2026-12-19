"use client";

import { useMemo, useState } from "react";
import { useLive } from "@/lib/live";
import type { Loaded } from "@/lib/api";
import { formatBasisPoints, formatMinorBig } from "@/lib/format";
import { buildReport, exportBlocker, makeExport, type Kind, type Report, type Source } from "@/lib/report";
import { saveText } from "@/lib/download";
import { Card, Empty } from "@/components/dashboard/Card";
import { LiveBadge, Page, StatusPill, th } from "@/components/ui";
import { ghostBtn, primaryBtn } from "@/components/forms/Inputs";

// A report should be complete, so it reads more than other screens do: 50 pages of 100 rows from each list.
const MAX_PAGES = 50;

const COLOR: Record<string, string> = { SETTLED: "#4ecb06", QUEUED: "#cdd6c4", DELAYED: "#e0a458", HELD: "#8c9f82", VALIDATED: "#a9b88f", REJECTED: "#d9694a" };
const BATCH_COLOR: Record<string, string> = { COMPLETED: "#4ecb06", FAILED: "#d9694a", CANCELLED: "#9aa59a", RUNNING: "#e0a458", CALCULATED: "#a9b88f", CREATED: "#cdd6c4" };

/** A Loaded list as the report's input: its rows and whether paging cut it short. null when it could not be read. */
function source<T>(l: Loaded<T[]> | null): Source<T> | null {
  return l && l.ok ? { rows: l.data, truncated: l.truncated === true, unsafe: l.unsafe } : null;
}

const FILES: { kind: Kind; label: string; hint: string }[] = [
  { kind: "settlement", label: "Settlement summary", hint: "Settled, reversed and rejected value; batches by status" },
  { kind: "status", label: "Payment status", hint: "Count, value and share per status" },
  { kind: "liquidity", label: "Bank liquidity", hint: "One row per bank: available, open payments, shortfall" },
];

type Saved = { filename: string; bytes: number; rows: number; partial: boolean };

export function ReportsView() {
  // exact: amounts above 2^53 paise arrive as bigint, so the sums and the files below are exact.
  const live = useLive({ payments: true, batches: true, network: true, exact: true, maxPages: MAX_PAGES });
  const net = live.network && live.network.ok ? live.network : null;
  const report = useMemo(
    () => buildReport({
      payments: source(live.payments), batches: source(live.batches),
      nodes: net ? { rows: net.data.nodes, truncated: false, unsafe: net.unsafe } : null,
    }),
    [live.payments, live.batches, net],
  );
  const [saved, setSaved] = useState<Saved | null>(null);

  const download = (kind: Kind) => {
    if (!live.at) return;
    // The clock is read here, in the click handler, never while rendering.
    const made = makeExport(report, kind, { dataAt: live.at.toISOString(), exportedAt: new Date().toISOString() });
    if (!made.ok) return;
    setSaved({ filename: made.filename, bytes: saveText(made.filename, made.text), rows: made.rows, partial: made.partial });
  };

  const warnings = [...new Set([...report.warnings.settlement, ...report.warnings.status, ...report.warnings.liquidity])];
  const reason = (l: Loaded<unknown> | null) => (l && !l.ok ? l.reason : null);
  const st = report.status, se = report.settlement, lq = report.liquidity;

  return (
    <Page eyebrow="Reports" title="Operations report"
      right={<>
        <span className="contents print:hidden"><LiveBadge live={live} /></span>
        <button type="button" onClick={() => window.print()} className="inline-flex items-center gap-2 rounded-full border border-ink/15 bg-white px-4 py-2 text-[13px] font-semibold transition-colors hover:bg-sage/40 print:hidden">
          <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden><path d="M7 9V4h10v5M7 17H5a1 1 0 0 1-1-1v-6a1 1 0 0 1 1-1h14a1 1 0 0 1 1 1v6a1 1 0 0 1-1 1h-2M7 14h10v6H7z" /></svg>
          Print / Save as PDF
        </button>
      </>}
      summary="Settlement, payment status and liquidity at a glance, computed live from the simulated backend.">

      {warnings.length > 0 && (
        <div role="alert" className="mt-6 rounded-2xl border border-[#e0a458]/60 bg-[#fbf1dd] px-4 py-3 text-[13px] leading-relaxed text-[#6f4a10]">
          <p className="font-semibold">This report is incomplete.</p>
          <ul className="mt-1 list-disc space-y-1 pl-5">{warnings.map((w) => <li key={w}>{w.replace(/^PARTIAL DATA: /, "")}</li>)}</ul>
          <p className="mt-1 text-[12.5px]">Downloaded files carry the same warning and have &ldquo;-partial&rdquo; in their name. This page reads at most {(MAX_PAGES * 100).toLocaleString("en-IN")} rows from each list; use the API with its cursor for exact totals.</p>
        </div>
      )}

      <div className="mt-8 grid grid-cols-1 items-start gap-5 lg:grid-cols-12">
        <nav aria-label="Report sections" className="hidden rounded-[22px] border border-ink/[0.08] bg-card p-5 lg:sticky lg:top-6 lg:col-span-3 lg:block print:hidden">
          <p className="text-[10.5px] font-semibold uppercase tracking-[0.14em] text-ink/40">In this report</p>
          <ol className="mt-3 space-y-1 text-[13.5px] font-medium">
            {[["export", "Export"], ["settlement", "Settlement summary"], ["status", "Payment status"], ["liquidity", "Bank liquidity"]].map(([id, label], i) => (
              <li key={id}><a href={`#${id}`} className="flex items-center gap-3 rounded-lg px-2 py-2 text-ink/70 transition-colors hover:bg-sage/40 hover:text-ink"><span className="tnum flex h-6 w-6 items-center justify-center rounded-md bg-sage/50 text-[11px] font-bold">{i === 0 ? "↓" : i}</span>{label}</a></li>
            ))}
          </ol>
          <p className="mt-5 border-t border-ink/[0.08] pt-4 text-[11.5px] leading-relaxed text-ink/45">All amounts are simulated INR. Figures are read from the API when the page loads.</p>
        </nav>

        <div className="flex min-w-0 flex-col gap-5 lg:col-span-9">
          <Card className="scroll-mt-6 print:hidden" title="Export" subtitle="CSV files for a spreadsheet, or print the page to PDF">
            <div id="export" className="-mt-20 pt-20" aria-hidden />
            <div className="grid gap-3 sm:grid-cols-3">
              {FILES.map((f) => {
                const blocked = live.loading ? "Loading…" : exportBlocker(report, f.kind);
                return (
                  <div key={f.kind} className="flex flex-col justify-between gap-3 rounded-2xl border border-ink/[0.08] bg-white p-4">
                    <div><p className="text-[13.5px] font-semibold">{f.label}</p><p className="mt-1 text-[12px] leading-snug text-ink/50">{f.hint}</p></div>
                    <button type="button" className={ghostBtn} disabled={blocked !== null} onClick={() => download(f.kind)}>Download CSV</button>
                  </div>
                );
              })}
            </div>
            <div className="mt-3 flex flex-wrap items-center gap-3">
              <button type="button" className={primaryBtn} disabled={live.loading || exportBlocker(report, "all") !== null} onClick={() => download("all")}>Download all three in one CSV</button>
              <p className="text-[12px] text-ink/50">One file with three titled blocks, for reading in a spreadsheet. Import the single files if you want a table.</p>
            </div>
            {!live.loading && (["status", "liquidity"] as const).map((k) => report[k] === null && (
              <p key={k} className="mt-3 text-[12.5px] text-clay">{exportBlocker(report, k)} Reason: {reason(k === "liquidity" ? live.network : live.payments)}</p>
            ))}
            {saved && (
              <p role="status" className="mt-4 rounded-xl bg-lime-soft/60 px-4 py-3 text-[12.5px] leading-relaxed text-ink/75">
                Saved <b className="break-all">{saved.filename}</b> · {saved.rows} rows · {saved.bytes.toLocaleString("en-IN")} bytes.
                {saved.partial ? <b className="text-[#8a5a12]"> The data was cut off by paging; the file says so.</b> : " The data was read in full."}
                {" "}The browser puts it in its download folder.
              </p>
            )}
            <p className="mt-4 text-[12px] leading-relaxed text-ink/45">
              Every amount is written twice: as integer paise (<span className="font-mono">*_minor</span>, exact) and as a plain rupee decimal (<span className="font-mono">*_rupees</span>). Text that a spreadsheet could read as a formula starts with an apostrophe.
              For PDF, use Print / Save as PDF and pick &ldquo;Save as PDF&rdquo; as the destination.
            </p>
          </Card>

          <Card className="scroll-mt-6" title="1 · Settlement summary" subtitle="How much value has settled, and how batches ended" aside={report.warnings.settlement.length > 0 ? <PartialPill /> : undefined}>
            <div id="settlement" className="-mt-20 pt-20" aria-hidden />
            {!se ? <Empty text={reason(live.payments) ? `Unavailable: ${reason(live.payments)}` : "Loading…"} /> : (
              <div className="grid gap-6 sm:grid-cols-[1.1fr_1fr]">
                <div>
                  <p className="text-[11px] font-semibold uppercase tracking-[0.14em] text-ink/45">Net settled value</p>
                  <p className="tnum mt-2 break-words text-[40px] font-semibold leading-none tracking-[-0.03em]">{formatMinorBig(se.netSettledAmount)}</p>
                  <p className="mt-2 text-[13px] text-ink/55">{se.settledCount} of {se.payments} payments settled · {formatBasisPoints(se.settledBp)}</p>
                  {se.reversedCount > 0 && <p className="mt-1 text-[12px] text-ink/50">{formatMinorBig(se.settledAmount)} settled, less {formatMinorBig(se.reversedAmount)} reversed ({se.reversedCount} payment{se.reversedCount === 1 ? "" : "s"}).</p>}
                  <div className="mt-5 flex h-3 overflow-hidden rounded-full bg-ink/[0.07]" role="img" aria-label="Payment value by status">
                    {st?.lines.map((l) => <div key={l.status} style={{ width: `${l.amountBp / 100}%`, background: COLOR[l.status] ?? "#999" }} title={`${l.status}: ${formatMinorBig(l.amount)}`} />)}
                  </div>
                  <p className="mt-2 text-[11.5px] text-ink/45">Bar = share of total payment value by status ({formatMinorBig(se.amount)}).</p>
                </div>
                <div>
                  <p className="text-[11px] font-semibold uppercase tracking-[0.14em] text-ink/45">Settlement batches · {live.batches?.ok ? live.batches.data.length : "—"}</p>
                  {se.batches ? (
                    <ul className="mt-3 divide-y divide-ink/[0.07] text-[13px]">
                      {se.batches.map((b) => (
                        <li key={b.status} className="flex items-center gap-3 py-2.5"><i className="h-2.5 w-2.5 rounded-full" style={{ background: BATCH_COLOR[b.status] ?? "#999" }} /><span className="flex-1 text-ink/70">{b.status.charAt(0) + b.status.slice(1).toLowerCase()}</span><b className="tnum">{b.batches}</b></li>
                      ))}
                    </ul>
                  ) : <p className="mt-3 text-[13px] text-ink/45">Batch data unavailable{reason(live.batches) ? `: ${reason(live.batches)}` : ""}.</p>}
                  {se.rejectedCount > 0 && <p className="mt-3 text-[12px] text-ink/50">{se.rejectedCount} payment{se.rejectedCount === 1 ? " was" : "s were"} rejected ({formatMinorBig(se.rejectedAmount)}).</p>}
                </div>
              </div>
            )}
          </Card>

          <Card className="scroll-mt-6" title="2 · Payment status summary" subtitle="Count, value and share per status" aside={report.warnings.status.length > 0 ? <PartialPill /> : undefined}>
            <div id="status" className="-mt-20 pt-20" aria-hidden />
            {!st ? <Empty text={reason(live.payments) ? `Unavailable: ${reason(live.payments)}` : "No payment data."} /> : st.count === 0 ? <Empty text="There are no payments yet." /> : <StatusTable report={report} />}
          </Card>

          <Card className="scroll-mt-6" title="3 · Bank liquidity summary" subtitle="Available liquidity versus open outgoing obligations">
            <div id="liquidity" className="-mt-20 pt-20" aria-hidden />
            <div className="grid gap-x-8 gap-y-4 sm:grid-cols-3">
              <Fig k="Total available" v={lq ? formatMinorBig(lq.available) : "—"} />
              <Fig k="Open outgoing" v={lq ? formatMinorBig(lq.openOut) : "—"} />
              <Fig k="Banks short" v={lq ? `${lq.shortCount} of ${lq.lines.length}` : "—"} bad />
            </div>
            {lq ? <Shortfalls report={report} /> : <div className="mt-6"><Empty text={`Obligation data is unavailable${reason(live.network) ? `: ${reason(live.network)}` : ""}.`} /></div>}
          </Card>

          <p className="hidden text-[11.5px] leading-relaxed text-ink/55 print:block">
            Simulated data. Educational simulation only: no real banks and no real money.
            {live.at && ` Data read from the API at ${live.at.toLocaleString("en-IN")}.`}
          </p>
        </div>
      </div>
    </Page>
  );
}

function PartialPill() {
  return <span className="shrink-0 rounded-full border border-[#e0a458]/60 bg-[#fbf1dd] px-3 py-1 text-[11px] font-bold uppercase tracking-wider text-[#8a5a12]">Partial data</span>;
}

function StatusTable({ report }: { report: Report }) {
  const st = report.status!;
  return (
    <div className="-mx-2 overflow-x-auto sm:-mx-3">
      <table className="w-full min-w-[26rem] text-sm">
        <thead><tr><th className={th}>Status</th><th className={`${th} text-right`}>Payments</th><th className={`${th} text-right`}>Value</th><th className={`${th} w-[30%]`}>Share of payments</th></tr></thead>
        <tbody>
          {st.lines.map((l) => (
            <tr key={l.status} className="border-t border-ink/[0.07] transition-colors hover:bg-sage/30">
              <td className="px-3 py-3"><StatusPill status={l.status} /></td>
              <td className="tnum px-3 py-3 text-right font-semibold">{l.count}</td>
              <td className="tnum whitespace-nowrap px-3 py-3 text-right">{formatMinorBig(l.amount)}</td>
              <td className="px-3 py-3"><div className="flex items-center gap-2"><div className="h-2 flex-1 overflow-hidden rounded-full bg-ink/[0.07]"><div className="h-full rounded-full" style={{ width: `${l.countBp / 100}%`, background: COLOR[l.status] ?? "#999" }} /></div><span className="tnum w-14 text-right text-xs text-ink/50">{formatBasisPoints(l.countBp)}</span></div></td>
            </tr>
          ))}
          <tr className="border-t-2 border-ink/20 font-semibold"><td className="px-3 py-3">Total</td><td className="tnum px-3 py-3 text-right">{st.count}</td><td className="tnum whitespace-nowrap px-3 py-3 text-right">{formatMinorBig(st.amount)}</td><td /></tr>
        </tbody>
      </table>
    </div>
  );
}

function Shortfalls({ report }: { report: Report }) {
  const short = report.liquidity!.lines.filter((l) => l.short).sort((a, b) => (a.shortfall === b.shortfall ? 0 : a.shortfall > b.shortfall ? -1 : 1));
  return (
    <div className="-mx-2 mt-6 overflow-x-auto sm:-mx-3">
      <table className="w-full min-w-[26rem] text-sm">
        <thead><tr><th className={th}>Largest shortfalls</th><th className={`${th} text-right`}>Available</th><th className={`${th} text-right`}>Open outgoing</th><th className={`${th} text-right`}>Shortfall</th></tr></thead>
        <tbody>
          {short.slice(0, 6).map((l) => (
            <tr key={l.bankCode} className="border-t border-ink/[0.07] transition-colors hover:bg-sage/30">
              <td className="px-3 py-3 font-semibold">{l.bankCode}</td>
              <td className="tnum whitespace-nowrap px-3 py-3 text-right">{formatMinorBig(l.available)}</td>
              <td className="tnum whitespace-nowrap px-3 py-3 text-right">{formatMinorBig(l.openOut)}</td>
              <td className="tnum whitespace-nowrap px-3 py-3 text-right font-semibold text-clay">{formatMinorBig(l.shortfall)}</td>
            </tr>
          ))}
          {short.length === 0 && <tr><td colSpan={4} className="px-3 py-4 text-center text-ink/45">No bank is short of liquidity.</td></tr>}
        </tbody>
      </table>
      {short.length > 6 && <p className="px-3 pt-3 text-xs text-ink/45">Top 6 of {short.length} banks short. The CSV lists every bank.</p>}
    </div>
  );
}

/** A headline figure. Very large amounts get a smaller size, so they stay on one line instead of breaking mid-number. */
function Fig({ k, v, bad }: { k: string; v: string; bad?: boolean }) {
  const size = v.length > 22 ? "text-[17px]" : v.length > 16 ? "text-[20px]" : "text-[26px]";
  return <div className="min-w-0"><p className="text-[11px] font-semibold uppercase tracking-[0.14em] text-ink/45">{k}</p><p className={`tnum mt-1.5 whitespace-nowrap font-semibold leading-tight tracking-[-0.02em] ${size} ${bad ? "text-clay" : ""}`}>{v}</p></div>;
}
