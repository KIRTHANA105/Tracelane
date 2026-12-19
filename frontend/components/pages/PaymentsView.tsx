"use client";

import { useMemo, useState } from "react";
import Link from "next/link";
import { dataOf, useLive } from "@/lib/live";
import { formatMinor } from "@/lib/format";
import { Card, Empty } from "@/components/dashboard/Card";
import { Priority } from "@/components/dashboard/RecentPayments";
import { Chip, LiveBadge, Page, SearchBox, StatusPill, th } from "@/components/ui";
import { CreatePaymentForm } from "@/components/forms/PaymentForm";

const PAGE = 15;
const ORDER = ["QUEUED", "DELAYED", "HELD", "VALIDATED", "SETTLED", "REJECTED"];

export function PaymentsView() {
  const [version, setVersion] = useState(0); // bumps after a payment is created, so the list re-reads the real data
  const [creating, setCreating] = useState(false);
  const live = useLive({ payments: true, banks: true }, version);
  const [status, setStatus] = useState("ALL");
  const [query, setQuery] = useState("");
  const [limit, setLimit] = useState(PAGE);

  const payments = dataOf(live.payments);
  const codes = useMemo(() => new Map((dataOf(live.banks) ?? []).map((b) => [b.id, b.bank_code])), [live.banks]);

  const stats = useMemo(() => {
    const by: Record<string, { n: number; v: number }> = {};
    let total = 0;
    for (const p of payments ?? []) { (by[p.status] ??= { n: 0, v: 0 }); by[p.status].n++; by[p.status].v += p.amount_minor; total += p.amount_minor; }
    return { by, total };
  }, [payments]);

  const statuses = ORDER.filter((s) => stats.by[s]).concat(Object.keys(stats.by).filter((s) => !ORDER.includes(s)));
  const q = query.trim().toLowerCase();
  const rows = (payments ?? []).filter((p) =>
    (status === "ALL" || p.status === status) &&
    (!q || p.external_ref.toLowerCase().includes(q) || p.id.startsWith(q) || (codes.get(p.payer_bank_id) ?? "").toLowerCase().includes(q) || (codes.get(p.payee_bank_id) ?? "").toLowerCase().includes(q)));
  const more = live.payments && live.payments.ok && live.payments.truncated ? "+" : "";

  return (
    <Page eyebrow="Payments" title="Payments" right={<LiveBadge live={live} />}
      summary={payments ? `${payments.length}${more} simulated payments worth ${formatMinor(stats.total)} in total.` : "Every simulated payment and where it stands."}>
      {live.payments && !live.payments.ok ? (
        <div className="mt-8"><Empty text={`Payments could not be loaded: ${live.payments.reason}`} /></div>
      ) : (
        <div className="mt-8 grid grid-cols-1 items-start gap-5 lg:grid-cols-12">
          {/* Status rail: filter + distribution in one */}
          <section className="min-w-0 rounded-[26px] border border-ink/[0.08] bg-card p-5 shadow-[var(--shadow-soft)] lg:sticky lg:top-6 lg:col-span-3">
            <h2 className="text-[11px] font-semibold uppercase tracking-[0.14em] text-ink/45">Filter by status</h2>
            <ul className="mt-3 flex flex-wrap gap-2 lg:flex-col lg:gap-1">
              {[["ALL", payments?.length ?? 0, stats.total] as const, ...statuses.map((s) => [s, stats.by[s].n, stats.by[s].v] as const)].map(([s, n, v]) => {
                const on = status === s;
                return (
                  <li key={s}>
                    <button type="button" onClick={() => { setStatus(s); setLimit(PAGE); }} aria-pressed={on}
                      className={`relative w-full overflow-hidden rounded-xl px-3.5 py-2.5 text-left transition-colors ${on ? "bg-ink text-white" : "bg-sage/30 hover:bg-sage/55"}`}>
                      <span className="flex items-center justify-between gap-3 text-[13px] font-semibold"><span className="capitalize">{s === "ALL" ? "All payments" : s.toLowerCase()}</span><span className="tnum">{n}</span></span>
                      <span className={`tnum mt-0.5 hidden text-[11px] lg:block ${on ? "text-white/60" : "text-ink/45"}`}>{formatMinor(v)}</span>
                    </button>
                  </li>
                );
              })}
            </ul>
          </section>

          <div className="min-w-0 space-y-5 lg:col-span-9">
          <Card title="New payment" subtitle="Create a simulated payment. It is queued for settlement."
            aside={<Chip active={creating} onClick={() => setCreating((c) => !c)}>{creating ? "Hide form" : "New payment"}</Chip>}>
            {creating ? (dataOf(live.banks) ? <CreatePaymentForm banks={dataOf(live.banks)!} onDone={() => setVersion((v) => v + 1)} />
              : <Empty text="Banks could not be loaded, so a payment cannot be created. Reload the page to try again." />)
              : <p className="text-[13px] text-ink/50">Choose the banks, an amount in rupees and a priority. Open any payment below to see its history and hold, release or cancel it.</p>}
          </Card>
          <Card title="Payment ledger view" subtitle={`${rows.length} shown · newest first`}>
            <SearchBox value={query} onChange={(v) => { setQuery(v); setLimit(PAGE); }} placeholder="Search reference, payment ID or bank code" />
            <div className="-mx-2 mt-5 sm:-mx-3">
              <table className="w-full table-fixed text-sm">
                <thead><tr>
                  <th className={`${th} w-[34%] sm:w-[27%]`}>Payment</th>
                  <th className={th}>Route</th>
                  <th className={`${th} hidden w-[9%] md:table-cell`}>Priority</th>
                  <th className={`${th} w-[26%] text-right sm:w-[17%]`}>Amount</th>
                  <th className={`${th} hidden w-[17%] sm:table-cell`}>Status</th>
                  <th className={`${th} hidden w-[13%] text-right xl:table-cell`}>Created</th>
                </tr></thead>
                <tbody>
                  {rows.slice(0, limit).map((p) => (
                    <tr key={p.id} className="border-t border-ink/[0.07] transition-colors hover:bg-sage/30">
                      <td className="px-3 py-3.5">
                        <Link href={`/payments/${p.id}`} className="block truncate font-mono text-[12.5px] font-semibold underline-offset-2 hover:text-olive hover:underline" title={`Open ${p.external_ref}`}>{p.external_ref}</Link>
                        <span className="mt-0.5 block truncate font-mono text-[10.5px] text-ink/40" title={p.id}>#{p.id.slice(0, 8)}</span>
                      </td>
                      <td className="px-3 py-3.5">
                        <span className="flex flex-wrap items-center gap-x-1.5 text-[12.5px] font-semibold">{codes.get(p.payer_bank_id) ?? "?"}
                          <svg width="14" height="10" viewBox="0 0 14 10" className="text-ink/30" aria-label="to"><path d="M1 5h11M8 1l4 4-4 4" fill="none" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" strokeLinejoin="round" /></svg>
                          {codes.get(p.payee_bank_id) ?? "?"}</span>
                        <span className="mt-1.5 inline-block sm:hidden"><StatusPill status={p.status} reversed={p.reversed} /></span>
                      </td>
                      <td className="hidden px-3 py-3.5 md:table-cell"><Priority level={p.priority} /></td>
                      <td className="tnum px-3 py-3.5 text-right text-[13px] font-semibold">{formatMinor(p.amount_minor)}</td>
                      <td className="hidden px-3 py-3.5 sm:table-cell"><StatusPill status={p.status} reversed={p.reversed} /></td>
                      <td className="hidden whitespace-nowrap px-3 py-3.5 text-right xl:table-cell"><span className="block text-[12px] font-medium">{new Date(p.created_at).toLocaleDateString("en-IN", { day: "2-digit", month: "short" })}</span><span className="block text-[11px] text-ink/45">{new Date(p.created_at).toLocaleTimeString("en-IN", { hour: "2-digit", minute: "2-digit" })}</span></td>
                    </tr>
                  ))}
                </tbody>
              </table>
              {rows.length === 0 && !live.loading && <div className="px-3 pt-4"><Empty text="No payments match these filters." /></div>}
            </div>
            <div className="mt-4 flex items-center justify-between text-xs text-ink/50">
              <span>Showing {Math.min(limit, rows.length)} of {rows.length}</span>
              {rows.length > limit && <button type="button" onClick={() => setLimit(limit + PAGE)} className="rounded-full bg-ink px-4 py-2 text-xs font-semibold text-white transition-colors hover:bg-olive">Show {Math.min(PAGE, rows.length - limit)} more</button>}
            </div>
          </Card>
          </div>
        </div>
      )}
    </Page>
  );
}
