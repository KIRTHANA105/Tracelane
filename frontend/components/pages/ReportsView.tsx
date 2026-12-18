"use client";

import { useMemo, useState } from "react";
import { dataOf, useLive } from "@/lib/live";
import { formatMinor, formatMinorShort } from "@/lib/format";
import { Card, Empty } from "@/components/dashboard/Card";
import { DemoBadge, LiveBadge, Notice, Page, StatusPill, th } from "@/components/ui";

const ORDER = ["SETTLED", "QUEUED", "DELAYED", "HELD", "VALIDATED", "REJECTED"];
const COLOR: Record<string, string> = { SETTLED: "#4ecb06", QUEUED: "#cdd6c4", DELAYED: "#e0a458", HELD: "#8c9f82", VALIDATED: "#a9b88f", REJECTED: "#d9694a" };

export function ReportsView() {
  const live = useLive({ payments: true, batches: true, network: true, accounts: true });
  const [exported, setExported] = useState(false);
  const payments = dataOf(live.payments), batches = dataOf(live.batches), net = dataOf(live.network), accounts = dataOf(live.accounts);

  const st = useMemo(() => {
    const by: Record<string, { n: number; v: number }> = {};
    let n = 0, v = 0;
    for (const p of payments ?? []) { (by[p.status] ??= { n: 0, v: 0 }); by[p.status].n++; by[p.status].v += p.amount_minor; n++; v += p.amount_minor; }
    return { by, n, v, list: ORDER.filter((s) => by[s]).concat(Object.keys(by).filter((s) => !ORDER.includes(s))) };
  }, [payments]);
  const bc = useMemo(() => (batches ?? []).reduce<Record<string, number>>((m, b) => ({ ...m, [b.status]: (m[b.status] ?? 0) + 1 }), {}), [batches]);
  const totalAvail = (accounts ?? []).filter((a) => a.kind === "PARTICIPANT").reduce((s, a) => s + a.available_balance_minor, 0);
  const short = (net?.nodes ?? []).filter((n) => n.insufficient_liquidity).map((n) => ({ n, gap: n.open_outgoing_minor - n.available_balance_minor })).sort((a, b) => b.gap - a.gap);
  const openOut = (net?.nodes ?? []).reduce((s, n) => s + n.open_outgoing_minor, 0);
  const settled = st.by.SETTLED, rejected = st.by.REJECTED;

  return (
    <Page eyebrow="Reports" title="Operations report" right={<><LiveBadge live={live} /><button type="button" onClick={() => setExported(true)} className="inline-flex items-center gap-2 rounded-full border border-ink/15 bg-white px-4 py-2 text-[13px] font-semibold transition-colors hover:bg-sage/40"><svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden><path d="M12 4v11M7 10l5 5 5-5M5 20h14" /></svg>Export <DemoBadge>demo</DemoBadge></button></>}
      summary="Settlement, payment status and liquidity at a glance, computed live from the simulated backend.">
      {exported && <div className="mt-6"><Notice><b>Export is a demo placeholder.</b> No file was generated. Report generation is not implemented.</Notice></div>}

      <div className="mt-8 grid grid-cols-1 items-start gap-5 lg:grid-cols-12">
        <nav aria-label="Report sections" className="hidden rounded-[22px] border border-ink/[0.08] bg-card p-5 lg:sticky lg:top-6 lg:col-span-3 lg:block">
          <p className="text-[10.5px] font-semibold uppercase tracking-[0.14em] text-ink/40">In this report</p>
          <ol className="mt-3 space-y-1 text-[13.5px] font-medium">
            {[["settlement", "Settlement summary"], ["status", "Payment status"], ["liquidity", "Bank liquidity"]].map(([id, label], i) => (
              <li key={id}><a href={`#${id}`} className="flex items-center gap-3 rounded-lg px-2 py-2 text-ink/70 transition-colors hover:bg-sage/40 hover:text-ink"><span className="tnum flex h-6 w-6 items-center justify-center rounded-md bg-sage/50 text-[11px] font-bold">{i + 1}</span>{label}</a></li>
            ))}
          </ol>
          <p className="mt-5 border-t border-ink/[0.08] pt-4 text-[11.5px] leading-relaxed text-ink/45">All amounts are simulated INR. Figures are read from the API when the page loads.</p>
        </nav>

        <div className="flex min-w-0 flex-col gap-5 lg:col-span-9">
          <Card className="scroll-mt-6" title="1 · Settlement summary" subtitle="How much value has settled, and how batches ended">
            <div id="settlement" className="-mt-20 pt-20" aria-hidden />
            {!payments ? <Empty text={live.payments && !live.payments.ok ? `Unavailable: ${live.payments.reason}` : "Loading…"} /> : (
              <div className="grid gap-6 sm:grid-cols-[1.1fr_1fr]">
                <div>
                  <p className="text-[11px] font-semibold uppercase tracking-[0.14em] text-ink/45">Settled value</p>
                  <p className="tnum mt-2 break-words text-[40px] font-semibold leading-none tracking-[-0.03em]">{formatMinor(settled?.v ?? 0)}</p>
                  <p className="mt-2 text-[13px] text-ink/55">{settled?.n ?? 0} of {st.n} payments · {st.n ? Math.round(((settled?.n ?? 0) / st.n) * 100) : 0}% settled</p>
                  <div className="mt-5 flex h-3 overflow-hidden rounded-full bg-ink/[0.07]" role="img" aria-label="Payment value by status">
                    {st.list.map((s) => <div key={s} style={{ width: `${(st.by[s].v / st.v) * 100}%`, background: COLOR[s] ?? "#999" }} title={`${s}: ${formatMinor(st.by[s].v)}`} />)}
                  </div>
                  <p className="mt-2 text-[11.5px] text-ink/45">Bar = share of total payment value by status ({formatMinor(st.v)}).</p>
                </div>
                <div>
                  <p className="text-[11px] font-semibold uppercase tracking-[0.14em] text-ink/45">Settlement batches · {batches ? batches.length : "—"}</p>
                  {batches ? (
                    <ul className="mt-3 divide-y divide-ink/[0.07] text-[13px]">
                      {[["COMPLETED", "Completed", "#4ecb06"], ["FAILED", "Failed", "#d9694a"], ["CANCELLED", "Cancelled", "#9aa59a"]].map(([k, label, c]) => (
                        <li key={k} className="flex items-center gap-3 py-2.5"><i className="h-2.5 w-2.5 rounded-full" style={{ background: c }} /><span className="flex-1 text-ink/70">{label}</span><b className="tnum">{bc[k] ?? 0}</b></li>
                      ))}
                    </ul>
                  ) : <p className="mt-3 text-[13px] text-ink/45">Batch data unavailable.</p>}
                  {rejected && <p className="mt-3 text-[12px] text-ink/50">{rejected.n} payments were rejected ({formatMinor(rejected.v)}).</p>}
                </div>
              </div>
            )}
          </Card>

          <Card title="2 · Payment status summary" subtitle="Count, value and share per status">
            <div id="status" className="-mt-20 pt-20" aria-hidden />
            {!payments ? <Empty text="No payment data." /> : (
              <div className="-mx-2 overflow-x-auto sm:-mx-3">
                <table className="w-full min-w-[26rem] text-sm">
                  <thead><tr><th className={th}>Status</th><th className={`${th} text-right`}>Payments</th><th className={`${th} text-right`}>Value</th><th className={`${th} w-[30%]`}>Share of payments</th></tr></thead>
                  <tbody>
                    {st.list.map((s) => (
                      <tr key={s} className="border-t border-ink/[0.07] transition-colors hover:bg-sage/30">
                        <td className="px-3 py-3"><StatusPill status={s} /></td>
                        <td className="tnum px-3 py-3 text-right font-semibold">{st.by[s].n}</td>
                        <td className="tnum whitespace-nowrap px-3 py-3 text-right">{formatMinor(st.by[s].v)}</td>
                        <td className="px-3 py-3"><div className="flex items-center gap-2"><div className="h-2 flex-1 overflow-hidden rounded-full bg-ink/[0.07]"><div className="h-full rounded-full" style={{ width: `${(st.by[s].n / st.n) * 100}%`, background: COLOR[s] ?? "#999" }} /></div><span className="tnum w-9 text-right text-xs text-ink/50">{Math.round((st.by[s].n / st.n) * 100)}%</span></div></td>
                      </tr>
                    ))}
                    <tr className="border-t-2 border-ink/20 font-semibold"><td className="px-3 py-3">Total</td><td className="tnum px-3 py-3 text-right">{st.n}</td><td className="tnum whitespace-nowrap px-3 py-3 text-right">{formatMinor(st.v)}</td><td /></tr>
                  </tbody>
                </table>
              </div>
            )}
          </Card>

          <Card title="3 · Bank liquidity summary" subtitle="Available liquidity versus open outgoing obligations">
            <div id="liquidity" className="-mt-20 pt-20" aria-hidden />
            <div className="grid gap-x-8 gap-y-4 sm:grid-cols-3">
              <Fig k="Total available" v={accounts ? formatMinor(totalAvail) : "—"} />
              <Fig k="Open outgoing" v={net ? formatMinor(openOut) : "—"} />
              <Fig k="Banks short" v={net ? `${net.totals.insufficient_liquidity_bank_count} of ${net.snapshot.bank_count}` : "—"} bad />
            </div>
            {net ? (
              <div className="-mx-2 mt-6 overflow-x-auto sm:-mx-3">
                <table className="w-full min-w-[26rem] text-sm">
                  <thead><tr><th className={th}>Largest shortfalls</th><th className={`${th} text-right`}>Available</th><th className={`${th} text-right`}>Open outgoing</th><th className={`${th} text-right`}>Shortfall</th></tr></thead>
                  <tbody>
                    {short.slice(0, 6).map(({ n, gap }) => (
                      <tr key={n.bank_id} className="border-t border-ink/[0.07] transition-colors hover:bg-sage/30">
                        <td className="px-3 py-3 font-semibold">{n.bank_code}</td>
                        <td className="tnum px-3 py-3 text-right">{formatMinorShort(n.available_balance_minor)}</td>
                        <td className="tnum px-3 py-3 text-right">{formatMinorShort(n.open_outgoing_minor)}</td>
                        <td className="tnum px-3 py-3 text-right font-semibold text-clay">{formatMinorShort(gap)}</td>
                      </tr>
                    ))}
                    {short.length === 0 && <tr><td colSpan={4} className="px-3 py-4 text-center text-ink/45">No bank is short of liquidity.</td></tr>}
                  </tbody>
                </table>
                {short.length > 6 && <p className="px-3 pt-3 text-xs text-ink/45">Top 6 of {short.length} banks short.</p>}
              </div>
            ) : <div className="mt-6"><Empty text={`Obligation data is unavailable${live.network && !live.network.ok ? `: ${live.network.reason}` : ""}.`} /></div>}
          </Card>
        </div>
      </div>
    </Page>
  );
}

function Fig({ k, v, bad }: { k: string; v: string; bad?: boolean }) {
  return <div><p className="text-[11px] font-semibold uppercase tracking-[0.14em] text-ink/45">{k}</p><p className={`tnum mt-1.5 break-words text-[26px] font-semibold leading-tight tracking-[-0.02em] ${bad ? "text-clay" : ""}`}>{v}</p></div>;
}
