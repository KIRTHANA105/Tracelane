"use client";

import { useState } from "react";
import Link from "next/link";
import { formatMinor, formatMinorBig } from "@/lib/format";
import { ledgerTotals, type LedgerTransaction, type QueueItem } from "@/lib/clearing";
import { usePaged } from "@/lib/usePaged";
import { Card, Empty } from "@/components/dashboard/Card";
import { Chip, th } from "@/components/ui";
import { LoadingBlock, ProblemBanner } from "@/components/states";

const when = (iso: string) => new Date(iso).toLocaleString("en-IN", { day: "2-digit", month: "short", hour: "2-digit", minute: "2-digit", second: "2-digit" });
const REFRESH = "rounded-full border border-ink/15 bg-white px-3.5 py-1.5 text-xs font-semibold transition-colors hover:bg-sage/40";
const MORE = "rounded-full bg-ink px-4 py-2 text-xs font-semibold text-white transition-colors hover:bg-olive disabled:opacity-40";

/** QUEUED and DELAYED payments, oldest first, with the latest attempt and the open batch that holds them. */
export function QueueCard({ bankCode, batchRef, refreshToken }: { bankCode: (id: string) => string; batchRef: (id: string) => string; refreshToken: number }) {
  const [status, setStatus] = useState<"ALL" | "QUEUED" | "DELAYED">("ALL");
  const queue = usePaged<QueueItem>(status === "ALL" ? "/settlement/queue" : `/settlement/queue?status=${status}`, 25, refreshToken);
  return (
    <Card title="Settlement queue" subtitle="Payments waiting to settle, oldest first." aside={<button type="button" onClick={queue.reload} className={REFRESH}>Refresh</button>}>
      <div className="flex flex-wrap gap-2" role="group" aria-label="Filter the queue">
        {(["ALL", "QUEUED", "DELAYED"] as const).map((s) => <Chip key={s} active={status === s} onClick={() => setStatus(s)}>{s === "ALL" ? "All" : s.toLowerCase()}</Chip>)}
      </div>
      <div className="mt-5">
        {queue.loading ? <LoadingBlock text="Loading the queue…" />
          : queue.problem && queue.items.length === 0 ? <ProblemBanner problem={queue.problem} problemKey="queue" onRetry={queue.reload} />
          : queue.items.length === 0 ? <Empty text={status === "ALL" ? "The queue is empty. No payment is waiting to settle." : `No ${status.toLowerCase()} payment.`} />
          : (
            <>
              <div className="-mx-2 overflow-x-auto sm:-mx-3">
                <table className="w-full min-w-[44rem] text-sm">
                  <thead><tr>
                    <th className={th}>Payment</th><th className={th}>Route</th><th className={`${th} text-right`}>Amount</th><th className={th}>Status</th>
                    <th className={th}>Latest attempt</th><th className={th}>Open batch</th>
                  </tr></thead>
                  <tbody>
                    {queue.items.map((p) => (
                      <tr key={p.id} className="border-t border-ink/[0.07] align-top transition-colors hover:bg-sage/30">
                        <td className="px-3 py-2.5 font-mono text-[12.5px] font-semibold"><Link href={`/payments/${p.id}`} className="underline-offset-2 hover:text-olive hover:underline">{p.external_ref}</Link></td>
                        <td className="whitespace-nowrap px-3 py-2.5 text-[12.5px] font-semibold">{bankCode(p.payer_bank_id)} → {bankCode(p.payee_bank_id)}</td>
                        <td className="tnum whitespace-nowrap px-3 py-2.5 text-right font-semibold">{formatMinor(p.amount_minor)}</td>
                        <td className="px-3 py-2.5 text-[12px]">{p.status.toLowerCase()}</td>
                        <td className="max-w-[16rem] px-3 py-2.5 text-[12px] leading-snug text-ink/60">
                          {p.latest_attempt ? <>pass {p.latest_attempt.pass_no}, try {p.latest_attempt.attempt_no}: {p.latest_attempt.result.toLowerCase()}{p.latest_attempt.reason ? ` · ${p.latest_attempt.reason}` : ""}</> : (p.status_reason ?? "never attempted")}
                        </td>
                        <td className="px-3 py-2.5 text-[12px]">{p.open_batch_id ? <span className="font-mono">{batchRef(p.open_batch_id)}</span> : <span className="text-ink/40">none</span>}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
              <div className="mt-3 flex items-center justify-between text-xs text-ink/50">
                <span>{queue.items.length} loaded</span>
                {queue.hasMore && <button type="button" onClick={queue.loadMore} disabled={queue.loadingMore} className={MORE}>{queue.loadingMore ? "Loading…" : "Load more"}</button>}
              </div>
              {queue.problem && <div className="mt-3"><ProblemBanner problem={queue.problem} problemKey="queue-more" onRetry={queue.reload} /></div>}
            </>
          )}
      </div>
    </Card>
  );
}

const TYPES = ["ALL", "SETTLEMENT", "LIQUIDITY_ADJUSTMENT", "COMPENSATION"] as const;
type LedgerType = (typeof TYPES)[number];
const TYPE_LABEL: Record<LedgerType, string> = { ALL: "All", SETTLEMENT: "Settlement", LIQUIDITY_ADJUSTMENT: "Liquidity", COMPENSATION: "Compensation" };

/** The append-only double-entry ledger, newest first. Each transaction expands to its entries and a balance check. */
export function LedgerCard({ accountLabel, paymentRef, refreshToken }: { accountLabel: (id: string) => string; paymentRef: (id: string) => string; refreshToken: number }) {
  const [type, setType] = useState<LedgerType>("ALL");
  const ledger = usePaged<LedgerTransaction>(type === "ALL" ? "/settlement/ledger" : `/settlement/ledger?type=${type}`, 25, refreshToken);
  const [open, setOpen] = useState<string | null>(null);
  return (
    <Card title="Ledger" subtitle="Double-entry and append-only: every transaction's debits equal its credits." aside={<button type="button" onClick={ledger.reload} className={REFRESH}>Refresh</button>}>
      <div className="flex flex-wrap gap-2" role="group" aria-label="Filter by type">
        {TYPES.map((t) => <Chip key={t} active={type === t} onClick={() => { setType(t); setOpen(null); }}>{TYPE_LABEL[t]}</Chip>)}
      </div>
      <div className="mt-5">
        {ledger.loading ? <LoadingBlock text="Loading the ledger…" />
          : ledger.problem && ledger.items.length === 0 ? <ProblemBanner problem={ledger.problem} problemKey="ledger" onRetry={ledger.reload} />
          : ledger.items.length === 0 ? <Empty text={type === "ALL" ? "The ledger is empty. A settled payment writes the first entries." : `No ${TYPE_LABEL[type].toLowerCase()} transaction yet.`} />
          : (
            <>
              <ul className="divide-y divide-ink/[0.07]">
                {ledger.items.map((t) => {
                  const totals = ledgerTotals(t.entries);
                  const isOpen = open === t.id;
                  return (
                    <li key={t.id}>
                      <button type="button" onClick={() => setOpen(isOpen ? null : t.id)} aria-expanded={isOpen}
                        className="flex w-full flex-wrap items-center justify-between gap-x-4 gap-y-1 rounded-xl px-3 py-3 text-left transition-colors hover:bg-sage/30">
                        <span className="min-w-0">
                          <span className="block text-[13px] font-semibold">{TYPE_LABEL[t.transaction_type] ?? t.transaction_type}{t.payment_id ? <span className="ml-2 font-mono text-[12px] font-medium text-ink/60">{paymentRef(t.payment_id)}</span> : null}</span>
                          <span className="block truncate text-[11.5px] text-ink/50">{t.description ?? "no description"} · {when(t.created_at)}</span>
                        </span>
                        <span className="tnum flex items-center gap-3 text-[13px] font-semibold">
                          {formatMinorBig(totals.debit)}
                          <span className={`rounded-full px-2 py-0.5 text-[10.5px] font-semibold ${totals.balanced ? "bg-lime-soft text-olive" : "bg-[#f1d4cb] text-clay"}`}>{totals.balanced ? "balanced" : "UNBALANCED"}</span>
                          <svg className={`transition-transform ${isOpen ? "rotate-180" : ""}`} width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" aria-hidden><path d="M6 9l6 6 6-6" /></svg>
                        </span>
                      </button>
                      {isOpen && (
                        <div className="mx-3 mb-3 overflow-x-auto rounded-xl bg-white">
                          <table className="w-full min-w-[22rem] text-sm">
                            <thead><tr><th className={`${th} pt-3`}>Account</th><th className={`${th} pt-3 text-right`}>Debit</th><th className={`${th} pt-3 text-right`}>Credit</th></tr></thead>
                            <tbody>
                              {t.entries.map((e, i) => (
                                <tr key={i} className="border-t border-ink/[0.07]">
                                  <td className="px-3 py-2 text-[12.5px] font-semibold">{accountLabel(e.account_id)}</td>
                                  <td className="tnum px-3 py-2 text-right">{e.debit_minor > 0 ? formatMinor(e.debit_minor) : ""}</td>
                                  <td className="tnum px-3 py-2 text-right">{e.credit_minor > 0 ? formatMinor(e.credit_minor) : ""}</td>
                                </tr>
                              ))}
                              <tr className="border-t border-ink/15 font-semibold">
                                <td className="px-3 py-2 text-[12px] text-ink/50">Total</td>
                                <td className="tnum px-3 py-2 text-right">{formatMinorBig(totals.debit)}</td>
                                <td className="tnum px-3 py-2 text-right">{formatMinorBig(totals.credit)}</td>
                              </tr>
                            </tbody>
                          </table>
                          {(t.compensates_id || t.compensated_by_id) && <p className="px-3 pb-3 text-[11.5px] text-ink/50">{t.compensates_id ? "This transaction compensates an earlier one." : "A later transaction compensated this one."}</p>}
                        </div>
                      )}
                    </li>
                  );
                })}
              </ul>
              <div className="mt-3 flex items-center justify-between text-xs text-ink/50">
                <span>{ledger.items.length} loaded</span>
                {ledger.hasMore && <button type="button" onClick={ledger.loadMore} disabled={ledger.loadingMore} className={MORE}>{ledger.loadingMore ? "Loading…" : "Load more"}</button>}
              </div>
              {ledger.problem && <div className="mt-3"><ProblemBanner problem={ledger.problem} problemKey="ledger-more" onRetry={ledger.reload} /></div>}
            </>
          )}
      </div>
    </Card>
  );
}
