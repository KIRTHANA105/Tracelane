"use client";

import { useState } from "react";
import { formatMinor, formatMinorBig } from "@/lib/format";
import { describeFailure, request, type Readable } from "@/lib/http";
import {
  BATCH_STATUSES, canCalculate, canCancel, canRun, positionWord,
  type Batch, type BatchDetail, type BatchStatus, type Clearing, type Member,
} from "@/lib/clearing";
import type { Paged } from "@/lib/usePaged";
import { pageOf } from "@/lib/scenario";
import { Card, Empty } from "@/components/dashboard/Card";
import { Chip, th } from "@/components/ui";
import { LoadingBlock, ProblemBanner } from "@/components/states";
import { field } from "@/components/scenario/DisruptionForm";

const PILL: Record<BatchStatus, string> = {
  CREATED: "bg-sage/60 text-ink/70",
  CALCULATED: "bg-[#dfe9c9] text-olive",
  RUNNING: "bg-[#f6e3c4] text-[#8a5a12]",
  COMPLETED: "bg-lime-soft text-olive",
  FAILED: "bg-[#f1d4cb] text-clay",
  CANCELLED: "bg-ink/[0.07] text-ink/55",
};
const DOT: Record<BatchStatus, string> = { CREATED: "bg-sage-deep", CALCULATED: "bg-olive", RUNNING: "bg-[#e0a458] animate-pulse", COMPLETED: "bg-lime", FAILED: "bg-clay", CANCELLED: "bg-ink/30" };

export function BatchPill({ status }: { status: BatchStatus }) {
  return <span className={`inline-flex items-center gap-1.5 whitespace-nowrap rounded-full px-2.5 py-1 text-[11px] font-semibold ${PILL[status] ?? PILL.CREATED}`}><i className={`h-1.5 w-1.5 rounded-full ${DOT[status] ?? DOT.CREATED}`} />{status.toLowerCase()}</span>;
}

const FILTERS: ("ALL" | BatchStatus)[] = ["ALL", ...BATCH_STATUSES];
export type BatchFilter = "ALL" | BatchStatus;
export const batchListPath = (f: BatchFilter) => (f === "ALL" ? "/clearing/batches" : `/clearing/batches?status=${f}`);

/** The batches, newest first, with a status filter. The page owns the paged data so it can pick a default batch. */
export function BatchList({ paged, filter, onFilter, selectedId, onSelect, title = "Batches", subtitle }: {
  paged: Paged<Batch>; filter: BatchFilter; onFilter: (f: BatchFilter) => void; selectedId: string | null; onSelect: (b: Batch) => void; title?: string; subtitle?: string;
}) {
  return (
    <Card title={title} subtitle={subtitle}
      aside={<button type="button" onClick={paged.reload} className="rounded-full border border-ink/15 bg-white px-3.5 py-1.5 text-xs font-semibold transition-colors hover:bg-sage/40">Refresh</button>}>
      <div className="flex flex-wrap gap-2" role="group" aria-label="Filter by status">
        {FILTERS.map((f) => <Chip key={f} active={filter === f} onClick={() => onFilter(f)}>{f === "ALL" ? "All" : f.toLowerCase()}</Chip>)}
      </div>
      <div className="mt-5">
        {paged.loading && paged.items.length === 0 ? <LoadingBlock text="Loading batches…" />
          : paged.problem && paged.items.length === 0 ? <ProblemBanner problem={paged.problem} problemKey="batches" onRetry={paged.reload} />
          : paged.items.length === 0 ? <Empty text={filter === "ALL" ? "No batch exists yet. Create one on the Clearing page." : `No ${filter.toLowerCase()} batch.`} />
          : (
            <ul className="divide-y divide-ink/[0.07]">
              {paged.items.map((b) => {
                const on = b.id === selectedId;
                return (
                  <li key={b.id}>
                    <button type="button" onClick={() => onSelect(b)} aria-current={on ? "true" : undefined}
                      className={`flex w-full flex-wrap items-center justify-between gap-x-4 gap-y-1.5 rounded-xl px-3 py-3 text-left transition-colors ${on ? "bg-ink text-white" : "hover:bg-sage/30"}`}>
                      <span className="min-w-0">
                        <span className="block truncate font-mono text-[12.5px] font-semibold">{b.batch_ref}</span>
                        <span className={`block text-[11.5px] ${on ? "text-white/60" : "text-ink/50"}`}>{b.strategy} · {b.payment_count} payment{b.payment_count === 1 ? "" : "s"} · {formatMinor(b.total_amount_minor)} · {new Date(b.created_at).toLocaleString("en-IN", { day: "2-digit", month: "short", hour: "2-digit", minute: "2-digit" })}</span>
                      </span>
                      <BatchPill status={b.status} />
                    </button>
                  </li>
                );
              })}
            </ul>
          )}
        {paged.problem && paged.items.length > 0 && <div className="mt-3"><ProblemBanner problem={paged.problem} problemKey="batches-more" onRetry={paged.reload} /></div>}
        {paged.hasMore && <div className="mt-4 text-center"><button type="button" onClick={paged.loadMore} disabled={paged.loadingMore} className="rounded-full bg-ink px-4 py-2 text-xs font-semibold text-white transition-colors hover:bg-olive disabled:opacity-40">{paged.loadingMore ? "Loading…" : "Load more batches"}</button></div>}
      </div>
    </Card>
  );
}

/**
 * The actions the batch's status allows: calculate (CREATED), run (CALCULATED, when `allowRun`), cancel (CREATED or
 * CALCULATED, with a reason). Every failure is shown readably; a 429 counts down its Retry-After before Try again.
 */
export function BatchActions({ batch, allowRun, onChanged, onRunStarted, disabled }: {
  batch: Batch; allowRun: boolean; onChanged: () => void; onRunStarted?: (b: Batch) => void; disabled?: boolean;
}) {
  const [busy, setBusy] = useState<"calculate" | "run" | "cancel" | null>(null);
  const [problem, setProblem] = useState<{ readable: Readable; key: number; retry: () => void } | null>(null);
  const [cancelling, setCancelling] = useState(false);
  const [reason, setReason] = useState("");
  const [reasonError, setReasonError] = useState("");

  const act = async (kind: "calculate" | "run" | "cancel", path: string, body?: unknown) => {
    setBusy(kind); setProblem(null);
    const res = await request<Batch>("POST", path, body);
    setBusy(null);
    if (!res.ok) {
      const readable = describeFailure(res.failure);
      setProblem({ readable, key: Date.now(), retry: () => void act(kind, path, body) }); // eslint-disable-line react-hooks/purity
      if (res.failure.kind === "http" && (res.failure.status === 409 || res.failure.status === 404)) onChanged(); // the batch is not what the screen thinks
      return;
    }
    setCancelling(false); setReason("");
    if (kind === "run") onRunStarted?.(res.body);
    onChanged();
  };

  const submitCancel = () => {
    const r = reason.trim();
    if (r.length < 1 || r.length > 500) { setReasonError("Give a reason of 1 to 500 characters."); return; }
    setReasonError("");
    void act("cancel", `/clearing/batches/${batch.id}/cancel`, { reason: r });
  };

  const none = !canCalculate(batch.status) && !(allowRun && canRun(batch.status)) && !canCancel(batch.status);
  return (
    <div>
      <div className="flex flex-wrap items-center gap-2.5">
        {canCalculate(batch.status) && (
          <button type="button" disabled={busy !== null || disabled} onClick={() => void act("calculate", `/clearing/batches/${batch.id}/calculate`)}
            className="rounded-full bg-lime px-5 py-2.5 text-[13.5px] font-bold text-ink shadow-[0_10px_22px_-12px_rgba(78,203,6,0.9)] transition-all hover:brightness-95 disabled:opacity-50">
            {busy === "calculate" ? "Calculating…" : "Calculate clearing"}
          </button>
        )}
        {allowRun && canRun(batch.status) && (
          <button type="button" disabled={busy !== null || disabled} onClick={() => void act("run", `/settlement/batches/${batch.id}/run`)}
            className="inline-flex items-center gap-2 rounded-full bg-lime px-5 py-2.5 text-[13.5px] font-bold text-ink shadow-[0_10px_22px_-12px_rgba(78,203,6,0.9)] transition-all hover:brightness-95 disabled:opacity-50">
            <svg width="13" height="13" viewBox="0 0 24 24" fill="currentColor" aria-hidden><path d="M7 4l13 8-13 8z" /></svg>{busy === "run" ? "Starting…" : "Run settlement"}
          </button>
        )}
        {canCancel(batch.status) && !cancelling && (
          <button type="button" disabled={busy !== null || disabled} onClick={() => setCancelling(true)}
            className="rounded-full border border-ink/15 bg-white px-4 py-2.5 text-[13px] font-semibold transition-colors hover:bg-sage/40 disabled:opacity-40">Cancel batch</button>
        )}
        {none && <span className="text-[12.5px] text-ink/50">{batch.status === "RUNNING" ? (allowRun ? "This batch is running. Its progress is shown below." : "This batch is running. Its progress is on the Settlement page.") : "Nothing more can be done to this batch."}</span>}
      </div>
      {cancelling && (
        <div className="mt-4 rounded-2xl border border-ink/10 bg-white p-4">
          <label className="block text-[12px] font-semibold text-ink/60">Why is this batch cancelled?
            <input className={`${field} mt-1.5`} value={reason} maxLength={500} onChange={(e) => { setReason(e.target.value); setReasonError(""); }} placeholder="e.g. wrong payments selected" />
          </label>
          {reasonError && <p role="alert" className="mt-1 text-[12px] font-medium text-clay">{reasonError}</p>}
          <p className="mt-2 text-xs text-ink/50">Its payments keep their status and can join another batch.</p>
          <div className="mt-3 flex gap-2">
            <button type="button" disabled={busy !== null} onClick={submitCancel} className="rounded-full bg-clay px-4 py-2 text-xs font-semibold text-white transition-colors hover:brightness-95 disabled:opacity-40">{busy === "cancel" ? "Cancelling…" : "Cancel this batch"}</button>
            <button type="button" disabled={busy !== null} onClick={() => { setCancelling(false); setReasonError(""); }} className="rounded-full border border-ink/15 bg-white px-4 py-2 text-xs font-semibold transition-colors hover:bg-sage/40">Keep it</button>
          </div>
        </div>
      )}
      {problem && <div className="mt-4"><ProblemBanner problem={problem.readable} problemKey={problem.key} onRetry={problem.retry} /></div>}
    </div>
  );
}

// ---- Clearing figures ----

export function ClearingFigures({ clearing }: { clearing: Clearing }) {
  const tiles: [string, string, string?][] = [
    ["Gross", formatMinor(clearing.gross_total_minor), "every payment settled one by one"],
    ["Bilateral net", formatMinor(clearing.bilateral_net_total_minor), "each pair of banks offset"],
    ["Multilateral net", formatMinor(clearing.multilateral_net_total_minor), "the most any bank group must fund"],
    ["Savings", formatMinor(clearing.savings_minor), `${clearing.savings_percent}% of gross (gross minus multilateral net)`],
  ];
  const short = clearing.banks.filter((b) => b.shortfall_minor > 0).length;
  return (
    <div>
      <ul className="grid grid-cols-[repeat(auto-fit,minmax(9.5rem,1fr))] gap-3">
        {tiles.map(([k, v, note]) => (
          <li key={k} className="rounded-2xl border border-ink/10 bg-white px-4 py-3.5">
            <p className="text-[11px] text-ink/50">{k}</p>
            <p className="tnum mt-1 break-words text-[20px] font-semibold leading-tight">{v}</p>
            {note && <p className="mt-1.5 text-[11px] leading-snug text-ink/45">{note}</p>}
          </li>
        ))}
      </ul>
      <p className="mt-3 text-xs leading-relaxed text-ink/50">Netting is <b>calculated and shown only</b>. Settlement still moves each payment on its own (gross), in the order of the schedule.
        {short > 0 ? <> <b className="text-clay">{short} bank{short === 1 ? "" : "s"} would be short</b> even on a net basis.</> : " No bank would be short on a net basis."}</p>

      <div className="-mx-2 mt-5 overflow-x-auto sm:-mx-3">
        <table className="w-full min-w-[38rem] text-sm">
          <thead><tr>
            <th className={th}>Bank</th><th className={`${th} text-right`}>Pays out</th><th className={`${th} text-right`}>Receives</th>
            <th className={`${th} text-right`}>Net position</th><th className={`${th} text-right`}>Available</th><th className={`${th} text-right`}>Shortfall</th>
          </tr></thead>
          <tbody>
            {clearing.banks.map((b) => (
              <tr key={b.bank_id} className="border-t border-ink/[0.07] transition-colors hover:bg-sage/30">
                <td className="px-3 py-3 font-semibold">{b.bank_code}</td>
                <td className="tnum whitespace-nowrap px-3 py-3 text-right">{formatMinor(b.gross_out_minor)}</td>
                <td className="tnum whitespace-nowrap px-3 py-3 text-right">{formatMinor(b.gross_in_minor)}</td>
                <td className={`tnum whitespace-nowrap px-3 py-3 text-right font-semibold ${b.net_position_minor < 0 ? "text-clay" : b.net_position_minor > 0 ? "text-olive" : ""}`}>
                  {formatMinorBig(b.net_position_minor)} <span className="text-[11px] font-normal text-ink/45">{positionWord(b.net_position_minor)}</span></td>
                <td className="tnum whitespace-nowrap px-3 py-3 text-right">{formatMinor(b.available_balance_minor)}</td>
                <td className={`tnum whitespace-nowrap px-3 py-3 text-right font-semibold ${b.shortfall_minor > 0 ? "text-clay" : "text-ink/40"}`}>{b.shortfall_minor > 0 ? formatMinor(b.shortfall_minor) : "none"}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      <p className="mt-2 text-[11.5px] text-ink/45">Net position = receives minus pays out. Shortfall = money still missing if the bank only paid its net amount.</p>

      {clearing.pairs.length > 0 && <Pairs clearing={clearing} />}
      {clearing.excluded_payments.length > 0 && (
        <p className="mt-4 rounded-xl bg-[#fbf1dd] px-3.5 py-2.5 text-[12.5px] leading-snug text-[#6f4a10]">
          {clearing.excluded_payments.length} payment{clearing.excluded_payments.length === 1 ? " was" : "s were"} left out of these figures because {clearing.excluded_payments.length === 1 ? "it was" : "they were"} no longer QUEUED or DELAYED when the batch was calculated.
        </p>
      )}
    </div>
  );
}

function Pairs({ clearing }: { clearing: Clearing }) {
  const [shown, setShown] = useState(8);
  const page = pageOf(clearing.pairs, shown, 8);
  return (
    <div className="mt-6">
      <p className="text-[11px] font-semibold uppercase tracking-[0.14em] text-ink/45">Bilateral view · {clearing.pairs.length} bank pair{clearing.pairs.length === 1 ? "" : "s"}</p>
      <div className="-mx-2 mt-2 overflow-x-auto sm:-mx-3">
        <table className="w-full min-w-[34rem] text-sm">
          <thead><tr><th className={th}>Pair</th><th className={`${th} text-right`}>A → B</th><th className={`${th} text-right`}>B → A</th><th className={`${th} text-right`}>Net</th><th className={`${th} text-right`}>Payments</th></tr></thead>
          <tbody>
            {page.rows.map((p) => (
              <tr key={`${p.bank_a_code}-${p.bank_b_code}`} className="border-t border-ink/[0.07]">
                <td className="px-3 py-2.5 font-semibold">{p.bank_a_code} ↔ {p.bank_b_code}</td>
                <td className="tnum whitespace-nowrap px-3 py-2.5 text-right">{formatMinor(p.a_to_b_minor)}</td>
                <td className="tnum whitespace-nowrap px-3 py-2.5 text-right">{formatMinor(p.b_to_a_minor)}</td>
                <td className="tnum whitespace-nowrap px-3 py-2.5 text-right font-semibold">{p.net_minor === 0 ? "even" : `${formatMinor(p.net_minor)} ${p.net_payer_code} → ${p.net_payee_code}`}</td>
                <td className="tnum px-3 py-2.5 text-right">{p.payment_count}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      {page.more > 0 && <button type="button" onClick={() => setShown(shown + 8)} className="mt-3 rounded-full bg-ink px-4 py-2 text-xs font-semibold text-white transition-colors hover:bg-olive">Show {page.more} more pairs</button>}
    </div>
  );
}

/** The batch's payments in schedule order (the order they will be attempted), once calculated. */
export function MembersTable({ detail }: { detail: BatchDetail }) {
  const [shown, setShown] = useState(15);
  const position = new Map((detail.schedule ?? []).map((id, i) => [id, i + 1]));
  const rows: Member[] = detail.schedule ? [...detail.members].sort((a, b) => (position.get(a.payment_id) ?? 0) - (position.get(b.payment_id) ?? 0)) : detail.members;
  const page = pageOf(rows, shown, 15);
  return (
    <div>
      <div className="-mx-2 overflow-x-auto sm:-mx-3">
        <table className="w-full min-w-[30rem] text-sm">
          <thead><tr>
            <th className={`${th} w-10`}>{detail.schedule ? "Order" : "#"}</th><th className={th}>Payment</th><th className={th}>Route</th>
            <th className={`${th} hidden sm:table-cell`}>Priority</th><th className={`${th} text-right`}>Amount</th><th className={`${th} hidden sm:table-cell`}>Status</th>
          </tr></thead>
          <tbody>
            {page.rows.map((m, i) => (
              <tr key={m.payment_id} className="border-t border-ink/[0.07] transition-colors hover:bg-sage/30">
                <td className="tnum px-3 py-2.5 text-ink/45">{detail.schedule ? position.get(m.payment_id) : i + 1}</td>
                <td className="px-3 py-2.5 font-mono text-[12.5px] font-semibold">{m.external_ref}</td>
                <td className="whitespace-nowrap px-3 py-2.5 text-[12.5px] font-semibold">{m.payer_bank_code} → {m.payee_bank_code}</td>
                <td className="tnum hidden px-3 py-2.5 sm:table-cell">{m.priority}</td>
                <td className="tnum whitespace-nowrap px-3 py-2.5 text-right font-semibold">{formatMinor(m.amount_minor)}</td>
                <td className="hidden px-3 py-2.5 text-[12px] text-ink/60 sm:table-cell">{m.status.toLowerCase()}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      <div className="mt-3 flex items-center justify-between text-xs text-ink/50">
        <span>Showing {page.rows.length} of {rows.length}{detail.schedule ? " · in the order the strategy chose" : ""}</span>
        {page.more > 0 && <button type="button" onClick={() => setShown(shown + 15)} className="rounded-full bg-ink px-4 py-2 text-xs font-semibold text-white transition-colors hover:bg-olive">Show {page.more} more</button>}
      </div>
    </div>
  );
}
