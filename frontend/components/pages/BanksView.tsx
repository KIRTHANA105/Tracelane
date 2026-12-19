"use client";

import { useMemo, useState } from "react";
import type { Bank, NetworkNode } from "@/lib/api";
import { dataOf, useLive } from "@/lib/live";
import { formatMinor, formatMinorShort } from "@/lib/format";
import { Card, Empty } from "@/components/dashboard/Card";
import { Priority } from "@/components/dashboard/RecentPayments";
import { Chip, LiveBadge, Page, SearchBox, StatusPill, th } from "@/components/ui";
import { ManageBanks } from "@/components/forms/BankForms";

type State = "short" | "covered" | "idle" | "unknown";
const META: Record<State, { label: string; cls: string; dot: string; bar: string }> = {
  short: { label: "Short", cls: "bg-[#f1d4cb] text-clay", dot: "bg-clay", bar: "#b4553a" },
  covered: { label: "Covered", cls: "bg-lime-soft text-olive", dot: "bg-lime", bar: "#4ecb06" },
  idle: { label: "No open payments", cls: "bg-sage/60 text-ink/70", dot: "bg-sage-deep", bar: "#8c9f82" },
  unknown: { label: "Unknown", cls: "bg-ink/[0.06] text-ink/50", dot: "bg-ink/30", bar: "#c9cdc9" },
};

type Row = { bank: Bank; available: number | null; outgoing: number | null; incoming: number | null; outCount: number; state: State; node: NetworkNode | null };
type Filter = "ALL" | State | "INACTIVE";
const PAGE = 14;

export function BanksView() {
  const [version, setVersion] = useState(0); // bumps after a form succeeds, so the page re-reads the real data
  const live = useLive({ banks: true, accounts: true, network: true, payments: true }, version);
  const [query, setQuery] = useState("");
  const [filter, setFilter] = useState<Filter>("ALL");
  const [limit, setLimit] = useState(PAGE);
  const [picked, setPicked] = useState<string | null>(null);

  const banks = dataOf(live.banks);
  const net = dataOf(live.network);
  const accounts = dataOf(live.accounts);
  const payments = dataOf(live.payments);

  const rows = useMemo<Row[]>(() => {
    if (!banks) return [];
    const nodes = new Map((net?.nodes ?? []).map((n) => [n.bank_id, n]));
    const acct = new Map((accounts ?? []).filter((a) => a.kind === "PARTICIPANT").map((a) => [a.bank_id, a]));
    return banks.filter((b) => !b.is_system).map((bank) => {
      const node = nodes.get(bank.id) ?? null;
      const available = acct.get(bank.id)?.available_balance_minor ?? node?.available_balance_minor ?? null;
      const state: State = !node ? "unknown" : node.insufficient_liquidity ? "short" : node.open_outgoing_minor > 0 ? "covered" : "idle";
      return { bank, available, outgoing: node?.open_outgoing_minor ?? null, incoming: node?.open_incoming_minor ?? null, outCount: node?.open_outgoing_count ?? 0, state, node };
    }).sort((a, b) => Number(b.state === "short") - Number(a.state === "short") || (b.outgoing ?? 0) - (a.outgoing ?? 0) || a.bank.bank_code.localeCompare(b.bank.bank_code));
  }, [banks, net, accounts]);

  const counts = useMemo(() => {
    const c = { short: 0, covered: 0, idle: 0, unknown: 0, inactive: 0 };
    for (const r of rows) { c[r.state]++; if (r.bank.status !== "ACTIVE") c.inactive++; }
    return c;
  }, [rows]);

  const q = query.trim().toLowerCase();
  const visible = rows.filter((r) =>
    (filter === "ALL" || (filter === "INACTIVE" ? r.bank.status !== "ACTIVE" : r.state === filter)) &&
    (!q || r.bank.bank_code.toLowerCase().includes(q) || r.bank.name.toLowerCase().includes(q)));
  const selected = rows.find((r) => r.bank.id === picked) ?? rows[0] ?? null;

  const pick = (id: string) => {
    setPicked(id);
    if (typeof window !== "undefined" && window.innerWidth < 1024) document.getElementById("bank-detail")?.scrollIntoView({ behavior: "smooth", block: "start" });
  };

  return (
    <Page eyebrow="Banks" title="Banks" right={<LiveBadge live={live} />}
      summary={rows.length ? `${rows.length} simulated participant banks. Shortages are listed first.` : "Participant banks, their liquidity and open obligations."}>
      {live.banks && !live.banks.ok ? (
        <div className="mt-8"><Empty text={`Banks could not be loaded: ${live.banks.reason}`} /></div>
      ) : (
        <>
          {/* Overview band: total + liquidity-state distribution (not a KPI grid) */}
          <section className="mt-8 grid gap-6 rounded-[26px] border border-ink/[0.08] bg-card p-6 shadow-[var(--shadow-soft)] sm:p-7 lg:grid-cols-[auto_1fr] lg:items-center lg:gap-12">
            <div>
              <p className="text-[11px] font-semibold uppercase tracking-[0.14em] text-ink/45">Total banks</p>
              <p className="tnum mt-2 text-[56px] font-semibold leading-none tracking-[-0.04em]">{live.loading ? "—" : rows.length}</p>
              <p className="mt-2 text-[13px] text-ink/50">{counts.inactive} paused or offline</p>
            </div>
            <div className="min-w-0">
              <div className="flex h-3 overflow-hidden rounded-full bg-ink/[0.07]">
                {(["short", "covered", "idle", "unknown"] as State[]).map((s) => counts[s] > 0 && (
                  <div key={s} style={{ width: `${(counts[s] / rows.length) * 100}%`, background: META[s].bar }} title={`${META[s].label}: ${counts[s]}`} />
                ))}
              </div>
              <ul className="mt-4 grid grid-cols-2 gap-x-6 gap-y-2 text-[13px] sm:grid-cols-4">
                {(["short", "covered", "idle", "unknown"] as State[]).map((s) => (
                  <li key={s} className="flex items-center gap-2">
                    <i className="h-2.5 w-2.5 rounded-full" style={{ background: META[s].bar }} />
                    <span className="text-ink/60">{META[s].label}</span>
                    <b className="tnum ml-auto font-semibold sm:ml-1">{counts[s]}</b>
                  </li>
                ))}
              </ul>
              {live.network && !live.network.ok && <p className="mt-3 text-xs text-clay">Obligations are unavailable ({live.network.reason}); liquidity status shows as unknown.</p>}
            </div>
          </section>

          <Card className="mt-5" title="Manage banks" subtitle="Create a bank, open its account and move simulated liquidity.">
            {banks && accounts ? <ManageBanks banks={banks} accounts={accounts} onChanged={() => setVersion((v) => v + 1)} />
              : live.loading ? <p className="text-[13px] text-ink/50">Loading…</p>
              : <Empty text="Banks and accounts could not be loaded, so these forms are unavailable. Reload the page to try again." />}
          </Card>

          <div className="mt-5 grid grid-cols-1 items-start gap-5 lg:grid-cols-12">
            <Card className="lg:col-span-7" title="Bank directory" subtitle="Select a bank to see its position">
              <div className="flex flex-col gap-3">
                <SearchBox value={query} onChange={(v) => { setQuery(v); setLimit(PAGE); }} placeholder="Search by bank code or name" />
                <div className="flex flex-wrap gap-2">
                  {([["ALL", "All"], ["short", "Short"], ["covered", "Covered"], ["idle", "No open payments"], ["INACTIVE", "Paused / offline"]] as [Filter, string][]).map(([f, label]) => (
                    <Chip key={f} active={filter === f} onClick={() => { setFilter(f); setLimit(PAGE); }}>{label}</Chip>
                  ))}
                </div>
              </div>
              <div className="-mx-2 mt-5 sm:-mx-3">
                <table className="w-full table-fixed text-sm">
                  <thead><tr>
                    <th className={`${th} w-[34%]`}>Bank</th>
                    <th className={`${th} text-right`}>Available</th>
                    <th className={`${th} hidden text-right sm:table-cell`}>Outgoing</th>
                    <th className={`${th} hidden text-right md:table-cell`}>Incoming</th>
                    <th className={`${th} w-[26%]`}>Liquidity</th>
                  </tr></thead>
                  <tbody>
                    {visible.slice(0, limit).map((r) => {
                      const m = META[r.state], on = selected?.bank.id === r.bank.id;
                      return (
                        <tr key={r.bank.id} onClick={() => pick(r.bank.id)} className={`cursor-pointer border-t border-ink/[0.07] transition-colors ${on ? "bg-lime-soft/60" : "hover:bg-sage/30"}`}>
                          <td className="px-3 py-3">
                            <button type="button" onClick={(e) => { e.stopPropagation(); pick(r.bank.id); }} className="block w-full text-left" aria-pressed={on}>
                              <span className="block truncate text-[13px] font-semibold">{r.bank.bank_code}</span>
                              <span className="block truncate text-[11px] text-ink/45">{r.bank.name.replace("Simulated ", "")}</span>
                            </button>
                          </td>
                          <td className="tnum px-3 py-3 text-right text-[13px] font-semibold">{r.available === null ? "—" : formatMinorShort(r.available)}</td>
                          <td className="tnum hidden px-3 py-3 text-right text-[13px] sm:table-cell">{r.outgoing === null ? "—" : formatMinorShort(r.outgoing)}</td>
                          <td className="tnum hidden px-3 py-3 text-right text-[13px] md:table-cell">{r.incoming === null ? "—" : formatMinorShort(r.incoming)}</td>
                          <td className="px-3 py-3"><span className={`inline-flex items-center gap-1.5 rounded-full px-2.5 py-1 text-[11px] font-semibold ${m.cls}`}><i className={`h-1.5 w-1.5 rounded-full ${m.dot}`} />{m.label}</span></td>
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
                {visible.length === 0 && !live.loading && <div className="px-3 pt-4"><Empty text="No banks match this filter." /></div>}
              </div>
              <div className="mt-4 flex items-center justify-between text-xs text-ink/50">
                <span>Showing {Math.min(limit, visible.length)} of {visible.length}</span>
                {visible.length > limit && <button type="button" onClick={() => setLimit(limit + PAGE)} className="rounded-full bg-ink px-4 py-2 text-xs font-semibold text-white transition-colors hover:bg-olive">Show {Math.min(PAGE, visible.length - limit)} more</button>}
              </div>
            </Card>

            <div id="bank-detail" className="scroll-mt-20 lg:sticky lg:top-6 lg:col-span-5">
              {selected ? <Detail row={selected} codes={new Map((banks ?? []).map((b) => [b.id, b.bank_code]))} net={net} payments={payments} /> : <Card title="Bank detail"><Empty text="Select a bank." /></Card>}
            </div>
          </div>
        </>
      )}
    </Page>
  );
}

function Detail({ row, codes, net, payments }: { row: Row; codes: Map<string, string>; net: ReturnType<typeof dataOf<import("@/lib/api").NetworkResponse>>; payments: import("@/lib/api").Payment[] | null }) {
  const { bank, node } = row, m = META[row.state];
  const out = (net?.edges ?? []).filter((e) => e.payer_bank_id === bank.id).sort((a, b) => b.total_minor - a.total_minor).slice(0, 4);
  const inc = (net?.edges ?? []).filter((e) => e.payee_bank_id === bank.id).sort((a, b) => b.total_minor - a.total_minor).slice(0, 4);
  const mine = (payments ?? []).filter((p) => p.payer_bank_id === bank.id || p.payee_bank_id === bank.id).slice(0, 5);
  const max = Math.max(row.available ?? 0, row.outgoing ?? 0, 1);
  const gap = (row.outgoing ?? 0) - (row.available ?? 0);

  return (
    <Card title={bank.bank_code} subtitle={bank.name}
      aside={<span className={`inline-flex items-center gap-1.5 rounded-full px-2.5 py-1 text-[11px] font-semibold ${m.cls}`}><i className={`h-1.5 w-1.5 rounded-full ${m.dot}`} />{m.label}</span>}>
      <div className="flex flex-wrap items-center gap-2 text-xs text-ink/50">
        <span className={`rounded-full px-2.5 py-1 font-semibold ${bank.status === "ACTIVE" ? "bg-lime-soft text-olive" : "bg-[#f6e3c4] text-[#8a5a12]"}`}>{bank.status.toLowerCase()}</span>
        <span className="font-mono">#{bank.id.slice(0, 8)}</span>
      </div>

      <div className="mt-5 space-y-3.5">
        <Meter label="Available liquidity" value={row.available} max={max} color="#4ecb06" />
        <Meter label={`Open outgoing${node ? ` (${row.outCount} payments)` : ""}`} value={row.outgoing} max={max} color={row.state === "short" ? "#b4553a" : "#5b6a2c"} />
        <Meter label="Open incoming" value={row.incoming} max={max} color="#8c9f82" />
      </div>
      {row.state === "short" && <p className="mt-3 rounded-xl bg-[#f1d4cb]/60 px-3.5 py-2.5 text-[12.5px] text-clay">Outgoing obligations exceed available liquidity by <b>{formatMinor(gap)}</b>.</p>}

      <div className="mt-6 grid gap-5 sm:grid-cols-2 lg:grid-cols-1 xl:grid-cols-2">
        <Counter title="Pays to" items={out.map((e) => ({ code: codes.get(e.payee_bank_id) ?? "?", total: e.total_minor }))} />
        <Counter title="Receives from" items={inc.map((e) => ({ code: codes.get(e.payer_bank_id) ?? "?", total: e.total_minor }))} />
      </div>

      <div className="mt-6">
        <p className="text-[10.5px] font-semibold uppercase tracking-[0.12em] text-ink/40">Latest payments</p>
        {mine.length === 0 ? <p className="mt-2 text-[13px] text-ink/45">No payments involve this bank.</p> : (
          <ul className="mt-2 divide-y divide-ink/[0.07]">
            {mine.map((p) => (
              <li key={p.id} className="flex items-center gap-3 py-2.5 text-[12.5px]">
                <span className="min-w-0 flex-1"><b className="block truncate font-mono text-[12px]">{p.external_ref}</b><span className="text-ink/45">{codes.get(p.payer_bank_id)} → {codes.get(p.payee_bank_id)}</span></span>
                <Priority level={p.priority} />
                <span className="tnum w-20 text-right font-semibold">{formatMinorShort(p.amount_minor)}</span>
                <StatusPill status={p.status} />
              </li>
            ))}
          </ul>
        )}
      </div>
    </Card>
  );
}

function Meter({ label, value, max, color }: { label: string; value: number | null; max: number; color: string }) {
  return (
    <div>
      <div className="flex items-baseline justify-between gap-3 text-[12px]"><span className="text-ink/55">{label}</span><span className="tnum font-semibold">{value === null ? "—" : formatMinor(value)}</span></div>
      <div className="mt-1.5 h-2.5 overflow-hidden rounded-full bg-ink/[0.07]"><div className="h-full rounded-full" style={{ width: `${value ? Math.max((value / max) * 100, 2) : 0}%`, background: color }} /></div>
    </div>
  );
}

function Counter({ title, items }: { title: string; items: { code: string; total: number }[] }) {
  return (
    <div>
      <p className="text-[10.5px] font-semibold uppercase tracking-[0.12em] text-ink/40">{title}</p>
      {items.length === 0 ? <p className="mt-2 text-[13px] text-ink/45">None</p> : (
        <ul className="mt-2 space-y-1.5">{items.map((i, k) => <li key={k} className="flex justify-between text-[13px]"><b className="font-semibold">{i.code}</b><span className="tnum text-ink/60">{formatMinorShort(i.total)}</span></li>)}</ul>
      )}
    </div>
  );
}
