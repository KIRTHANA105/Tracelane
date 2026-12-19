"use client";

import { useMemo, useState } from "react";
import Link from "next/link";
import { formatMinor } from "@/lib/format";
import { pageOf } from "@/lib/scenario";
import { STALL_SECONDS, isStalled, type Attempt, type Batch, type Outcome, type Results } from "@/lib/clearing";
import { validateReason } from "@/lib/forms";
import { describeMarkFailed, request, type Readable } from "@/lib/http";
import { field } from "@/components/scenario/DisruptionForm";
import type { BatchRun } from "@/lib/useBatchRun";
import { Empty } from "@/components/dashboard/Card";
import { Chip, th } from "@/components/ui";
import { ProblemBanner } from "@/components/states";

/** Elapsed seconds as "1 m 05 s". */
function clock(sec: number): string {
  return sec < 60 ? `${sec} s` : `${Math.floor(sec / 60)} m ${String(sec % 60).padStart(2, "0")} s`;
}

/**
 * Live progress of a RUNNING batch, from the results endpoint polled by useBatchRun: the share of payments
 * attempted at least once, the highest pass number so far, and settled / waiting / not yet attempted counts.
 */
export function RunProgress({ run, batch, onChanged }: { run: BatchRun; batch: Batch; onChanged: () => void }) {
  const p = run.progress;
  const pct = p ? p.attemptedBasisPoints / 100 : 0;
  const polling = run.phase === "polling";
  return (
    <div className="rounded-2xl border border-[#e0a458]/50 bg-[#fbf1dd]/60 p-5" aria-live="polite">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <p className="text-[14px] font-semibold text-[#6f4a10]">
          {run.phase === "polling" ? "Settlement is running…" : run.phase === "lost_contact" ? "Lost contact with the server" : run.phase === "gave_up" ? "Still running after 10 minutes" : "Batch not found"}
        </p>
        <p className="tnum text-[12.5px] text-[#6f4a10]/80">{polling ? `elapsed ${clock(run.elapsedSec)}` : `watched for ${clock(run.elapsedSec)}`}</p>
      </div>

      <div className="mt-3 h-2.5 overflow-hidden rounded-full bg-white" role="progressbar" aria-label="Payments attempted"
        aria-valuemin={0} aria-valuemax={100} aria-valuenow={p ? Math.round(pct) : undefined}>
        {p ? <div className="h-full rounded-full bg-lime transition-[width] duration-500" style={{ width: `${pct}%` }} />
          : <div className="h-full w-1/3 animate-pulse rounded-full bg-lime/70" />}
      </div>

      {p ? (
        <p className="tnum mt-3 text-[13px] leading-relaxed text-ink/70">
          <b>Pass {p.pass === 0 ? "1 (starting)" : p.pass}</b> · {p.settled} of {p.total} settled · {p.waiting} waiting for another pass · {p.notAttempted} not yet attempted
        </p>
      ) : (
        <p className="mt-3 text-[13px] text-ink/60">Waiting for the first progress report from the server…</p>
      )}
      <p className="mt-1 text-[11.5px] text-ink/45">Batch {batch.batch_ref}. Progress is read from the attempt log every other second.</p>

      {run.phase !== "polling" && (
        <div className="mt-4">
          <p className="text-[13px] leading-snug text-ink/70">
            {run.phase === "lost_contact" ? "Three requests in a row failed. The batch may still be running on the server."
              : run.phase === "gave_up" ? "This page stopped watching. The batch keeps running on the server; nothing was lost."
              : "The server no longer has this batch."}
          </p>
          {run.phase !== "not_found" && <button type="button" onClick={run.resume} className="mt-3 rounded-full bg-ink px-4 py-2 text-xs font-semibold text-white transition-colors hover:bg-olive">Check again</button>}
        </div>
      )}
      {run.problem && run.phase === "polling" && <div className="mt-4"><ProblemBanner problem={run.problem} problemKey={`poll-${run.elapsedSec}`} /></div>}
      <MarkFailed batch={batch} idleSec={run.phase === "polling" ? run.idleSec : 0} onChanged={onChanged} />
    </div>
  );
}

/**
 * Close a RUNNING batch as FAILED when its run died (a server crash leaves it RUNNING for ever). It is offered on
 * every running batch, and is called out when this page has seen no progress for STALL_SECONDS. The server only
 * agrees if no live run holds the batch: a live run answers 409 batch_run_in_progress, which is explained here.
 */
function MarkFailed({ batch, idleSec, onChanged }: { batch: Batch; idleSec: number; onChanged: () => void }) {
  const stalled = isStalled(idleSec);
  const [open, setOpen] = useState(false);
  const [reason, setReason] = useState("");
  const [reasonError, setReasonError] = useState("");
  const [busy, setBusy] = useState(false);
  const [problem, setProblem] = useState<{ readable: Readable; key: number } | null>(null);

  const start = () => {
    if (!open) setReason(stalled ? `No progress for ${idleSec} seconds; the server process was probably interrupted.` : "");
    setOpen(true);
  };
  const submit = async () => {
    const r = validateReason(reason);
    if (!r.ok) { setReasonError(r.error); return; }
    setReasonError(""); setProblem(null); setBusy(true);
    const res = await request<Batch>("POST", `/settlement/batches/${batch.id}/mark-failed`, { reason: r.reason });
    setBusy(false);
    if (!res.ok) {
      setProblem({ readable: describeMarkFailed(res.failure), key: Date.now() });
      if (res.failure.kind === "http" && (res.failure.code === "batch_status_conflict" || res.failure.status === 404)) onChanged(); // it is not RUNNING any more
      return;
    }
    onChanged();
  };

  return (
    <div className="mt-5 border-t border-[#e0a458]/40 pt-4">
      {stalled && !open && (
        <div role="status" className="mb-3 rounded-xl bg-[#f6e3c4] px-3.5 py-3 text-[13px] leading-snug text-[#6f4a10]">
          <b>No progress for {idleSec} s.</b> The batch may be stuck, for example because the server stopped mid-run. If you know the run is dead, mark the batch as failed. The server refuses if a live run still holds it.
        </div>
      )}
      {!open ? (
        <button type="button" onClick={start}
          className={stalled ? "rounded-full bg-clay px-4 py-2 text-xs font-semibold text-white transition-colors hover:brightness-95" : "text-xs font-semibold text-[#6f4a10] underline underline-offset-2 hover:text-ink"}>
          Mark as failed…
        </button>
      ) : (
        <div className="rounded-2xl border border-ink/10 bg-white p-4">
          <p className="text-[13px] font-semibold">Mark this batch as failed</p>
          <p className="mt-0.5 text-[12px] leading-snug text-ink/55">It ends as FAILED and its payments become available for a new batch. Use it only when the run has stopped (after {STALL_SECONDS} s without progress, or after a server restart). Nothing already settled is undone.</p>
          <label htmlFor="mf-reason" className="mt-3 block text-[12px] font-semibold text-ink/60">Reason</label>
          <input id="mf-reason" className={`${field} mt-1.5`} value={reason} maxLength={500} autoComplete="off" aria-invalid={reasonError ? true : undefined}
            onChange={(e) => { setReason(e.target.value); setReasonError(""); }} placeholder="e.g. server restarted during the run" />
          {reasonError && <p role="alert" className="mt-1 text-[12px] font-medium text-clay">{reasonError}</p>}
          <div className="mt-3 flex gap-2">
            <button type="button" disabled={busy} onClick={() => void submit()} className="rounded-full bg-clay px-4 py-2 text-xs font-semibold text-white transition-colors hover:brightness-95 disabled:opacity-40">{busy ? "Marking…" : "Mark as failed"}</button>
            <button type="button" disabled={busy} onClick={() => { setOpen(false); setProblem(null); setReasonError(""); }} className="rounded-full border border-ink/15 bg-white px-4 py-2 text-xs font-semibold transition-colors hover:bg-sage/40">Never mind</button>
          </div>
        </div>
      )}
      {problem && <div className="mt-3"><ProblemBanner problem={problem.readable} problemKey={problem.key} /></div>}
    </div>
  );
}

const RESULT_FILTERS = ["ALL", "SETTLED", "QUEUED", "NOT_ATTEMPTED", "SKIPPED"] as const;
type ResultFilter = (typeof RESULT_FILTERS)[number];
const RESULT_LABEL: Record<string, string> = { ALL: "All", SETTLED: "Settled", QUEUED: "Waiting", NOT_ATTEMPTED: "Not attempted", SKIPPED: "Skipped" };

function ResultPill({ result }: { result: string }) {
  const [cls, dot] = result === "SETTLED" ? ["bg-lime-soft text-olive", "bg-lime"] : result === "QUEUED" ? ["bg-[#f6e3c4] text-[#8a5a12]", "bg-[#e0a458]"] : ["bg-sage/60 text-ink/65", "bg-sage-deep"];
  return <span className={`inline-flex items-center gap-1.5 whitespace-nowrap rounded-full px-2.5 py-1 text-[11px] font-semibold ${cls}`}><i className={`h-1.5 w-1.5 rounded-full ${dot}`} />{RESULT_LABEL[result]?.toLowerCase() ?? result.toLowerCase()}</span>;
}

/** The outcome of a finished run: summary, one row per payment (pass number, attempts, raw reason), and the attempt log. */
export function RunResults({ results }: { results: Results }) {
  const s = results.summary;
  const [filter, setFilter] = useState<ResultFilter>("ALL");
  const [shown, setShown] = useState(15);
  const [logShown, setLogShown] = useState(15);
  const counts = useMemo(() => {
    const c: Record<string, number> = { ALL: results.outcomes.length };
    for (const o of results.outcomes) c[o.result] = (c[o.result] ?? 0) + 1;
    return c;
  }, [results.outcomes]);
  const rows: Outcome[] = filter === "ALL" ? results.outcomes : results.outcomes.filter((o) => o.result === filter);
  const page = pageOf(rows, shown, 15);
  const refOf = useMemo(() => new Map(results.outcomes.map((o) => [o.payment_id, o.external_ref])), [results.outcomes]);
  const log: Attempt[] = results.attempts;
  const logPage = pageOf(log, logShown, 15);

  const tiles: [string, string, string][] = [
    ["Settled", `${s.settled_count} of ${s.payments}`, formatMinor(s.settled_amount_minor)],
    ["Not settled", String(s.unsettled_count), formatMinor(s.unsettled_amount_minor)],
    ["Passes", String(s.passes), "rounds over the payments"],
    ["Not attempted", String(s.not_attempted_count), s.skipped_count > 0 ? `${s.skipped_count} skipped` : "none skipped"],
  ];
  return (
    <div className="grid grid-cols-[minmax(0,1fr)] gap-7">
      <ul className="grid grid-cols-[repeat(auto-fit,minmax(9.5rem,1fr))] gap-3">
        {tiles.map(([k, v, note]) => (
          <li key={k} className="rounded-2xl border border-ink/10 bg-white px-4 py-3.5">
            <p className="text-[11px] text-ink/50">{k}</p>
            <p className="tnum mt-1 text-[20px] font-semibold leading-tight">{v}</p>
            <p className="tnum mt-1.5 text-[11px] text-ink/45">{note}</p>
          </li>
        ))}
      </ul>

      <section>
        <h3 className="mb-3 text-[15px] font-semibold">Result per payment</h3>
        <div className="flex flex-wrap gap-2" role="group" aria-label="Filter by result">
          {RESULT_FILTERS.filter((f) => f === "ALL" || (counts[f] ?? 0) > 0).map((f) => (
            <Chip key={f} active={filter === f} onClick={() => { setFilter(f); setShown(15); }}>{RESULT_LABEL[f]} · {counts[f] ?? 0}</Chip>
          ))}
        </div>
        {rows.length === 0 ? <div className="mt-4"><Empty text="No payment in this batch." /></div> : (
          <>
            <div className="-mx-2 mt-3 overflow-x-auto sm:-mx-3">
              <table className="w-full min-w-[40rem] text-sm">
                <thead><tr>
                  <th className={th}>Payment</th><th className={`${th} text-right`}>Amount</th><th className={th}>Result</th>
                  <th className={`${th} text-right`}>Pass</th><th className={`${th} text-right`}>Attempts</th><th className={th}>Reason</th>
                </tr></thead>
                <tbody>
                  {page.rows.map((o) => (
                    <tr key={o.payment_id} className="border-t border-ink/[0.07] align-top transition-colors hover:bg-sage/30">
                      <td className="px-3 py-2.5 font-mono text-[12.5px] font-semibold"><Link href={`/payments/${o.payment_id}`} className="underline-offset-2 hover:text-olive hover:underline">{o.external_ref}</Link></td>
                      <td className="tnum whitespace-nowrap px-3 py-2.5 text-right font-semibold">{formatMinor(o.amount_minor)}</td>
                      <td className="px-3 py-2.5"><ResultPill result={o.result} /></td>
                      <td className="tnum px-3 py-2.5 text-right">{o.settled_in_pass ?? "–"}</td>
                      <td className="tnum px-3 py-2.5 text-right">{o.attempts}</td>
                      <td className="max-w-[18rem] px-3 py-2.5 text-[12px] leading-snug text-ink/60">{o.reason ?? (o.result === "SETTLED" ? "" : o.result === "NOT_ATTEMPTED" ? "never reached" : "")}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
            <div className="mt-3 flex items-center justify-between text-xs text-ink/50">
              <span>Showing {page.rows.length} of {rows.length}</span>
              {page.more > 0 && <button type="button" onClick={() => setShown(shown + 15)} className="rounded-full bg-ink px-4 py-2 text-xs font-semibold text-white transition-colors hover:bg-olive">Show {Math.min(15, page.more)} more</button>}
            </div>
          </>
        )}
      </section>

      <section>
        <h3 className="mb-1 text-[15px] font-semibold">Attempt log</h3>
        <p className="mb-3 text-[12.5px] text-ink/50">Every try, in the order it happened. A payment that could not settle waits and is tried again in the next pass.</p>
        {log.length === 0 ? <Empty text="No attempt was made." /> : (
          <>
            <div className="-mx-2 overflow-x-auto sm:-mx-3">
              <table className="w-full min-w-[34rem] text-sm">
                <thead><tr><th className={`${th} text-right`}>#</th><th className={th}>Payment</th><th className={`${th} text-right`}>Pass</th><th className={`${th} text-right`}>Try</th><th className={th}>Result</th><th className={th}>Reason</th></tr></thead>
                <tbody>
                  {logPage.rows.map((a) => (
                    <tr key={a.id} className="border-t border-ink/[0.07] align-top">
                      <td className="tnum px-3 py-2 text-right text-ink/45">{a.seq}</td>
                      <td className="px-3 py-2 font-mono text-[12.5px]">{refOf.get(a.payment_id) ?? a.payment_id.slice(0, 8)}</td>
                      <td className="tnum px-3 py-2 text-right">{a.pass_no}</td>
                      <td className="tnum px-3 py-2 text-right">{a.attempt_no}</td>
                      <td className="px-3 py-2"><ResultPill result={a.result} /></td>
                      <td className="max-w-[18rem] px-3 py-2 text-[12px] leading-snug text-ink/60">{a.reason ?? ""}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
            <div className="mt-3 flex items-center justify-between text-xs text-ink/50">
              <span>Showing {logPage.rows.length} of {log.length}</span>
              {logPage.more > 0 && <button type="button" onClick={() => setLogShown(logShown + 15)} className="rounded-full bg-ink px-4 py-2 text-xs font-semibold text-white transition-colors hover:bg-olive">Show {Math.min(15, logPage.more)} more</button>}
            </div>
          </>
        )}
      </section>
    </div>
  );
}
