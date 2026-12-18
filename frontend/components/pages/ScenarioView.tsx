"use client";

import { useMemo, useState } from "react";
import { dataOf, useLive } from "@/lib/live";
import { formatMinor } from "@/lib/format";
import { Card, Empty } from "@/components/dashboard/Card";
import { DemoBadge, LiveBadge, Notice, Page } from "@/components/ui";

type Kind = "shock" | "delay";
const OPEN = ["QUEUED", "DELAYED", "HELD", "VALIDATED"];
const SCENARIOS: { kind: Kind; title: string; text: string; icon: string }[] = [
  { kind: "shock", title: "Liquidity shock", text: "A bank suddenly loses part of its available liquidity.", icon: "M12 3v18M6 9l6-6 6 6" },
  { kind: "delay", title: "Delayed incoming payment", text: "An expected incoming payment arrives later than planned.", icon: "M12 7v5l3 2M21 12a9 9 0 1 1-18 0 9 9 0 0 1 18 0z" },
];

const field = "w-full rounded-xl border border-ink/10 bg-white px-3.5 py-2.5 text-[13.5px] outline-none transition-shadow focus:border-olive/50 focus:ring-4 focus:ring-lime/20";

export function ScenarioView() {
  const live = useLive({ banks: true, accounts: true, network: true, payments: true });
  const [kind, setKind] = useState<Kind>("shock");
  const [bankId, setBankId] = useState("");
  const [pct, setPct] = useState(40);
  const [slots, setSlots] = useState(3);
  const [paymentId, setPaymentId] = useState("");
  const [seed, setSeed] = useState(42);
  const [strategy, setStrategy] = useState("FIFO");
  const [ran, setRan] = useState<Date | null>(null);

  const banks = dataOf(live.banks), net = dataOf(live.network), payments = dataOf(live.payments), accounts = dataOf(live.accounts);
  const participants = useMemo(() => {
    const acct = new Map((accounts ?? []).filter((a) => a.kind === "PARTICIPANT").map((a) => [a.bank_id, a]));
    return (banks ?? []).filter((b) => !b.is_system && acct.has(b.id)).map((b) => ({ bank: b, available: acct.get(b.id)!.available_balance_minor }));
  }, [banks, accounts]);

  const chosen = participants.find((p) => p.bank.id === bankId) ?? participants.find((p) => p.available > 0) ?? participants[0] ?? null;
  const node = net?.nodes.find((n) => n.bank_id === chosen?.bank.id) ?? null;
  const codes = useMemo(() => new Map((banks ?? []).map((b) => [b.id, b.bank_code])), [banks]);
  const incoming = (payments ?? []).filter((p) => p.payee_bank_id === chosen?.bank.id && OPEN.includes(p.status));
  const picked = incoming.find((p) => p.id === paymentId) ?? incoming[0] ?? null;
  const afterAvail = chosen ? Math.floor((chosen.available * (100 - pct)) / 100) : null;

  const reset = <T,>(set: (v: T) => void) => (v: T) => { set(v); setRan(null); };

  return (
    <Page eyebrow="Scenario simulator" title="What-if scenarios" right={<><DemoBadge>Demo interface</DemoBadge><LiveBadge live={live} /></>}
      summary="Configure a disruption and compare it with today's real baseline.">
      <div className="mt-8">
        <Notice>
          <b>Demo only.</b> This screen is a design demonstration: the run button does <b>not</b> execute a simulation and no impact figures are produced.
          The &quot;before&quot; values are real data from the backend; the &quot;after&quot; side stays empty. The backend&apos;s scenario endpoints are not connected to this screen.
        </Notice>
      </div>

      <div className="mt-5 grid grid-cols-1 items-start gap-5 lg:grid-cols-12">
        <Card className="lg:col-span-4" title="1 · Choose a scenario">
          <div role="radiogroup" aria-label="Scenario" className="flex flex-col gap-3">
            {SCENARIOS.map((s) => {
              const on = kind === s.kind;
              return (
                <button key={s.kind} type="button" role="radio" aria-checked={on} onClick={() => { setKind(s.kind); setRan(null); }}
                  className={`flex items-start gap-3.5 rounded-2xl border p-4 text-left transition-all ${on ? "border-ink bg-ink text-white shadow-[0_12px_26px_-14px_rgba(2,9,7,0.6)]" : "border-ink/10 bg-white hover:border-olive/40 hover:bg-sage/25"}`}>
                  <span className={`mt-0.5 flex h-9 w-9 shrink-0 items-center justify-center rounded-xl ${on ? "bg-lime/20" : "bg-sage/50"}`}>
                    <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke={on ? "#4ecb06" : "#5b6a2c"} strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden><path d={s.icon} /></svg>
                  </span>
                  <span><span className="block text-[14.5px] font-semibold">{s.title}</span><span className={`mt-0.5 block text-[12.5px] leading-snug ${on ? "text-white/60" : "text-ink/50"}`}>{s.text}</span></span>
                </button>
              );
            })}
          </div>
        </Card>

        <Card className="lg:col-span-8" title="2 · Configure" subtitle={kind === "shock" ? "Liquidity shock parameters" : "Delayed incoming payment parameters"}>
          {live.banks && !live.banks.ok ? <Empty text={`Banks could not be loaded: ${live.banks.reason}`} /> : (
            <div className="grid gap-5 sm:grid-cols-2">
              <label className="block text-[12px] font-semibold text-ink/60">Target bank
                <select className={`${field} mt-1.5`} value={chosen?.bank.id ?? ""} onChange={(e) => reset(setBankId)(e.target.value)}>
                  {participants.map((p) => <option key={p.bank.id} value={p.bank.id}>{p.bank.bank_code} · {p.bank.name.replace("Simulated ", "")}</option>)}
                </select>
              </label>
              {kind === "shock" ? (
                <label className="block text-[12px] font-semibold text-ink/60">Liquidity lost: <b className="tnum text-ink">{pct}%</b>
                  <input type="range" min={10} max={100} step={5} value={pct} onChange={(e) => reset(setPct)(+e.target.value)} className="mt-3.5 block w-full accent-[#4ecb06]" />
                </label>
              ) : (
                <label className="block text-[12px] font-semibold text-ink/60">Delay: <b className="tnum text-ink">{slots} slot{slots > 1 ? "s" : ""}</b>
                  <input type="range" min={1} max={10} step={1} value={slots} onChange={(e) => reset(setSlots)(+e.target.value)} className="mt-3.5 block w-full accent-[#4ecb06]" />
                </label>
              )}
              {kind === "delay" && (
                <label className="block text-[12px] font-semibold text-ink/60 sm:col-span-2">Incoming payment to delay
                  <select className={`${field} mt-1.5`} value={picked?.id ?? ""} onChange={(e) => reset(setPaymentId)(e.target.value)} disabled={incoming.length === 0}>
                    {incoming.length === 0 && <option value="">No open incoming payments for this bank</option>}
                    {incoming.map((p) => <option key={p.id} value={p.id}>{p.external_ref} · from {codes.get(p.payer_bank_id)} · {formatMinor(p.amount_minor)}</option>)}
                  </select>
                </label>
              )}
              <label className="block text-[12px] font-semibold text-ink/60">Random seed
                <input type="number" className={`${field} mt-1.5`} value={seed} onChange={(e) => reset(setSeed)(+e.target.value)} />
              </label>
              <label className="block text-[12px] font-semibold text-ink/60">Settlement strategy
                <select className={`${field} mt-1.5`} value={strategy} onChange={(e) => reset(setStrategy)(e.target.value)}>
                  <option value="FIFO">FIFO</option><option value="PRIORITY">PRIORITY</option>
                </select>
              </label>
              <div className="flex flex-wrap items-center gap-3 sm:col-span-2">
                <button type="button" onClick={() => setRan(new Date())} disabled={!chosen}
                  className="inline-flex items-center gap-2 rounded-full bg-lime px-6 py-3 text-[14px] font-bold text-ink shadow-[0_10px_22px_-12px_rgba(78,203,6,0.9)] transition-all hover:brightness-95 disabled:opacity-50">
                  <svg width="14" height="14" viewBox="0 0 24 24" fill="currentColor" aria-hidden><path d="M7 4l13 8-13 8z" /></svg>Run simulation <DemoBadge>demo</DemoBadge>
                </button>
                <span className="text-xs text-ink/45">Demo button: shows a notice only.</span>
              </div>
            </div>
          )}
        </Card>
      </div>

      {/* Before vs after */}
      <section className="mt-5 grid grid-cols-1 gap-5 lg:grid-cols-12">
        <Card className="lg:col-span-5" title="Before" subtitle="Real baseline from the backend" aside={<span className="rounded-md bg-lime-soft px-2 py-0.5 text-[10.5px] font-bold uppercase tracking-wider text-olive">Live</span>}>
          {chosen ? (
            <dl className="space-y-3.5">
              <Row k="Bank" v={`${chosen.bank.bank_code}`} />
              <Row k="Available liquidity" v={formatMinor(chosen.available)} />
              <Row k="Open outgoing" v={node ? formatMinor(node.open_outgoing_minor) : "—"} />
              <Row k="Open incoming" v={node ? formatMinor(node.open_incoming_minor) : "—"} />
              <Row k="Liquidity status" v={node ? (node.insufficient_liquidity ? "Short" : "Covered") : "—"} tone={node?.insufficient_liquidity ? "bad" : undefined} />
              <div className="border-t border-ink/[0.08] pt-3.5">
                <Row k="Banks short, network-wide" v={net ? `${net.totals.insufficient_liquidity_bank_count} of ${net.snapshot.bank_count}` : "—"} />
                <div className="mt-3.5"><Row k="Open payments, network-wide" v={net ? String(net.totals.open_count) : "—"} /></div>
              </div>
            </dl>
          ) : <Empty text="No bank with an account is available." />}
        </Card>

        <Card className="lg:col-span-7" title="After" subtitle="Not computed in this demo" aside={<DemoBadge />}>
          <div className="rounded-2xl border border-dashed border-ink/20 bg-sage/15 p-5">
            <p className="text-[11px] font-semibold uppercase tracking-[0.14em] text-ink/45">Configured input (not a result)</p>
            {kind === "shock" && chosen ? (
              <p className="mt-2 text-[14px] leading-relaxed">{chosen.bank.bank_code} would start with <b className="tnum">{afterAvail === null ? "—" : formatMinor(afterAvail)}</b> available instead of <b className="tnum">{formatMinor(chosen.available)}</b> (−{pct}%). This is simple arithmetic on your input, not a simulation outcome.</p>
            ) : (
              <p className="mt-2 text-[14px] leading-relaxed">{picked ? <>Payment <b className="font-mono">{picked.external_ref}</b> ({formatMinor(picked.amount_minor)}) would arrive <b>{slots} slot{slots > 1 ? "s" : ""}</b> later.</> : "Choose a bank with an open incoming payment."}</p>
            )}
            <p className="mt-1 text-xs text-ink/45">Seed {seed} · strategy {strategy}</p>
          </div>
          <ul className="mt-4 grid gap-3 sm:grid-cols-3">
            {["Payments settled", "Payments delayed", "Banks short"].map((k) => (
              <li key={k} className="rounded-2xl border border-dashed border-ink/15 px-4 py-3.5">
                <p className="text-[11px] text-ink/50">{k}</p><p className="mt-1 text-[22px] font-semibold text-ink/25">—</p>
              </li>
            ))}
          </ul>
        </Card>
      </section>

      <div className="mt-5">
        <Card title="3 · Impact summary" aside={<DemoBadge />}>
          {ran ? (
            <Notice><b>Demo run at {ran.toLocaleTimeString("en-IN")}.</b> No simulation was executed, so there is no impact to report. Nothing was sent to the backend and no data changed.
              A real run would compare payments settled, delayed and banks short before and after, on a stored snapshot with seed {seed}.</Notice>
          ) : <Empty text="Press “Run simulation” to see the demo notice. This section will never show invented results." />}
        </Card>
      </div>
    </Page>
  );
}

function Row({ k, v, tone }: { k: string; v: string; tone?: "bad" }) {
  return <div className="flex items-baseline justify-between gap-4 text-[13px]"><dt className="text-ink/55">{k}</dt><dd className={`tnum text-right font-semibold ${tone === "bad" ? "text-clay" : ""}`}>{v}</dd></div>;
}
