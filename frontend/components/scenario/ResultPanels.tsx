"use client";

import { useState } from "react";
import { formatBasisPoints, formatMinor, formatMinorBig, sumMinor } from "@/lib/format";
import { CHANGE_LABEL, pageOf, signed, type AffectedChange, type Metrics, type ResultView, type Simulation } from "@/lib/scenario";
import { Card, Empty } from "@/components/dashboard/Card";
import { Chip, StatusPill, th } from "@/components/ui";

const STEP = 15;

type MetricRow = { label: string; before: string; after: string; change: string; tone: "good" | "bad" | "none" };

/** A change in a count where a lower number is better ("down") or a higher one is ("up"). */
function countRow(label: string, b: number | null, a: number | null, better: "up" | "down"): MetricRow {
  if (b === null || a === null) return { label, before: b === null ? "—" : String(b), after: a === null ? "—" : String(a), change: "", tone: "none" };
  const d = a - b;
  const good = better === "up" ? d > 0 : d < 0;
  return { label, before: String(b), after: String(a), change: signed(d), tone: d === 0 ? "none" : good ? "good" : "bad" };
}

function moneyRow(label: string, b: number, a: number, better: "up" | "down"): MetricRow {
  const d = sumMinor([a]) - sumMinor([b]);
  const good = better === "up" ? d > 0n : d < 0n;
  return { label, before: formatMinor(b), after: formatMinor(a), change: d === 0n ? "0" : `${d > 0n ? "+" : "−"}${formatMinorBig(d < 0n ? -d : d)}`, tone: d === 0n ? "none" : good ? "good" : "bad" };
}

export function metricRows(b: Metrics, a: Metrics): MetricRow[] {
  const bp = (m: Metrics) => formatBasisPoints(m.completion_basis_points);
  const dbp = a.completion_basis_points !== null && b.completion_basis_points !== null ? a.completion_basis_points - b.completion_basis_points : null;
  return [
    countRow("Payments in the run", b.payments_total, a.payments_total, "up"),
    countRow("Payments settled", b.settled_count, a.settled_count, "up"),
    moneyRow("Settled value", b.settled_amount_minor, a.settled_amount_minor, "up"),
    countRow("Still waiting", b.unsettled_count, a.unsettled_count, "down"),
    moneyRow("Waiting value", b.unsettled_amount_minor, a.unsettled_amount_minor, "down"),
    countRow("Failed", b.failed_count, a.failed_count, "down"),
    countRow("Rejected", b.rejected_count, a.rejected_count, "down"),
    { label: "Completion", before: bp(b), after: bp(a), change: dbp === null ? "" : `${dbp > 0 ? "+" : dbp < 0 ? "−" : ""}${formatBasisPoints(Math.abs(dbp))}`, tone: dbp === null || dbp === 0 ? "none" : dbp > 0 ? "good" : "bad" },
    countRow("Total delay (slots)", b.total_delay_slots, a.total_delay_slots, "down"),
    countRow("Longest delay (slots)", b.max_delay_slots, a.max_delay_slots, "down"),
    countRow("Deadlines missed", b.deadlines_missed_count, a.deadlines_missed_count, "down"),
    countRow("Settlement attempts", b.attempts_count, a.attempts_count, "down"),
  ];
}

const TONE = { good: "text-olive", bad: "text-clay", none: "text-ink/45" } as const;

export function BeforeAfter({ sim }: { sim: Simulation }) {
  const rows = metricRows(sim.baseline.metrics, sim.disrupted.metrics);
  const head = (id: string) => rows.find((r) => r.label === id)!;
  const tiles = [head("Payments settled"), head("Still waiting"), head("Failed")];
  return (
    <section className="mt-5 grid grid-cols-1 gap-5 lg:grid-cols-12">
      <Card className="lg:col-span-5" title="Before" subtitle="The same snapshot with no disruption"
        aside={<span className="rounded-md bg-sage/60 px-2 py-0.5 text-[10.5px] font-bold uppercase tracking-wider text-ink/60">Simulated baseline</span>}>
        <dl className="space-y-3.5">
          {rows.map((r) => <MetricLine key={r.label} k={r.label} v={r.before} />)}
        </dl>
        <p className="mt-4 text-xs text-ink/45">Slots with activity: {sim.baseline.slots_run.join(", ") || "none"}</p>
      </Card>

      <Card className="lg:col-span-7" title="After" subtitle="With the disruptions of this scenario"
        aside={<span className="rounded-md bg-lime-soft px-2 py-0.5 text-[10.5px] font-bold uppercase tracking-wider text-olive">Simulation confirmed</span>}>
        <ul className="grid gap-3 sm:grid-cols-3">
          {tiles.map((t) => (
            <li key={t.label} className="rounded-2xl border border-ink/10 bg-white px-4 py-3.5">
              <p className="text-[11px] text-ink/50">{t.label}</p>
              <p className="tnum mt-1 text-[24px] font-semibold leading-none">{t.after}</p>
              <p className={`tnum mt-1.5 text-[12px] font-semibold ${TONE[t.tone]}`}>{t.change === "" || t.change === "0" ? "no change" : `${t.change} vs before`}</p>
            </li>
          ))}
        </ul>
        <div className="-mx-2 mt-5 overflow-x-auto sm:-mx-3">
          <table className="w-full min-w-[22rem] text-sm">
            <thead><tr><th className={th}>Measure</th><th className={`${th} text-right`}>Before</th><th className={`${th} text-right`}>After</th><th className={`${th} text-right`}>Change</th></tr></thead>
            <tbody>
              {rows.map((r) => (
                <tr key={r.label} className="border-t border-ink/[0.07]">
                  <td className="px-3 py-2.5 text-[13px] text-ink/70">{r.label}</td>
                  <td className="tnum whitespace-nowrap px-3 py-2.5 text-right text-[13px]">{r.before}</td>
                  <td className="tnum whitespace-nowrap px-3 py-2.5 text-right text-[13px] font-semibold">{r.after}</td>
                  <td className={`tnum whitespace-nowrap px-3 py-2.5 text-right text-[13px] font-semibold ${TONE[r.tone]}`}>{r.change || "—"}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
        <p className="mt-3 text-xs text-ink/45">Slots with activity: {sim.disrupted.slots_run.join(", ") || "none"}. A slot is {sim.slot_minutes} simulated minutes.</p>
      </Card>
    </section>
  );
}

function MetricLine({ k, v }: { k: string; v: string }) {
  return <div className="flex items-baseline justify-between gap-4 text-[13px]"><dt className="text-ink/55">{k}</dt><dd className="tnum text-right font-semibold">{v}</dd></div>;
}

export function ImpactSummary({ sim }: { sim: Simulation }) {
  const s = sim.affected.summary;
  const targeted = sim.affected.payments.filter((p) => p.cause === "TARGETED").length;
  const b = sim.baseline.metrics, a = sim.disrupted.metrics;
  const settledDelta = sumMinor([a.settled_amount_minor]) - sumMinor([b.settled_amount_minor]);
  return (
    <Card title="3 · Impact summary" subtitle="Computed by comparing the two runs, never estimated"
      aside={<span className="rounded-md bg-lime-soft px-2 py-0.5 text-[10.5px] font-bold uppercase tracking-wider text-olive">Simulation confirmed</span>}>
      {s.count === 0 && settledDelta === 0n ? (
        <Empty text="These disruptions changed no payment's outcome in this simulation." />
      ) : (
        <>
          <ul className="grid gap-3 sm:grid-cols-2 xl:grid-cols-4">
            <Fig k="Payments affected" v={String(s.count)} note={`${targeted} targeted · ${s.count - targeted} knock-on`} />
            <Fig k={CHANGE_LABEL.NO_LONGER_SETTLES} v={String(s.no_longer_settles)} bad={s.no_longer_settles > 0} />
            <Fig k={CHANGE_LABEL.SETTLES_LATER} v={String(s.settles_later)} />
            <Fig k={CHANGE_LABEL.NOW_SETTLES} v={String(s.now_settles)} />
          </ul>
          <p className="mt-4 text-[13.5px] leading-relaxed text-ink/70">
            Settled value changes by <b className="tnum text-ink">{settledDelta < 0n ? "−" : settledDelta > 0n ? "+" : ""}{formatMinorBig(settledDelta < 0n ? -settledDelta : settledDelta)}</b>,
            and completion goes from <b className="tnum text-ink">{formatBasisPoints(b.completion_basis_points)}</b> to <b className="tnum text-ink">{formatBasisPoints(a.completion_basis_points)}</b>.
            <span className="text-ink/50"> <i>Targeted</i> means the disruption names the payment or its bank; <i>knock-on</i> means it was affected only through the queue and the liquidity of others.</span>
          </p>
        </>
      )}
    </Card>
  );
}

function Fig({ k, v, note, bad }: { k: string; v: string; note?: string; bad?: boolean }) {
  return (
    <li className="rounded-2xl border border-ink/10 bg-white px-4 py-3.5">
      <p className="text-[11px] text-ink/50">{k}</p>
      <p className={`tnum mt-1 text-[26px] font-semibold leading-none ${bad ? "text-clay" : ""}`}>{v}</p>
      {note && <p className="mt-1.5 text-[11.5px] text-ink/45">{note}</p>}
    </li>
  );
}

const CHANGE_STYLE: Record<AffectedChange, string> = {
  NO_LONGER_SETTLES: "bg-[#f1d4cb] text-clay",
  SETTLES_LATER: "bg-[#f6e3c4] text-[#8a5a12]",
  NOW_SETTLES: "bg-lime-soft text-olive",
};

export function AffectedList({ sim }: { sim: Simulation }) {
  const [change, setChange] = useState<AffectedChange | "ALL">("ALL");
  const [cause, setCause] = useState<"ALL" | "TARGETED" | "KNOCK_ON">("ALL");
  const [shown, setShown] = useState(STEP);
  const all = sim.affected.payments;
  const rows = all.filter((p) => (change === "ALL" || p.change === change) && (cause === "ALL" || p.cause === cause));
  const page = pageOf(rows, shown, STEP);
  const count = (f: (p: (typeof all)[number]) => boolean) => all.filter(f).length;

  return (
    <Card title="Affected payments" subtitle="Simulation confirmed: settles differently in the disrupted run than in the baseline"
      aside={<span className="rounded-md bg-lime-soft px-2 py-0.5 text-[10.5px] font-bold uppercase tracking-wider text-olive">Simulation confirmed</span>}>
      {all.length === 0 ? <Empty text="No payment settles differently in this simulation." /> : (
        <>
          <div className="flex flex-wrap items-center gap-2" role="group" aria-label="Filter by change">
            <Chip active={change === "ALL"} onClick={() => { setChange("ALL"); setShown(STEP); }}>All changes · {all.length}</Chip>
            {(Object.keys(CHANGE_LABEL) as AffectedChange[]).map((c) => (
              <Chip key={c} active={change === c} onClick={() => { setChange(c); setShown(STEP); }}>{CHANGE_LABEL[c]} · {count((p) => p.change === c)}</Chip>
            ))}
          </div>
          <div className="mt-2.5 flex flex-wrap items-center gap-2" role="group" aria-label="Filter by cause">
            <Chip active={cause === "ALL"} onClick={() => { setCause("ALL"); setShown(STEP); }}>Any cause</Chip>
            <Chip active={cause === "TARGETED"} onClick={() => { setCause("TARGETED"); setShown(STEP); }}>Targeted · {count((p) => p.cause === "TARGETED")}</Chip>
            <Chip active={cause === "KNOCK_ON"} onClick={() => { setCause("KNOCK_ON"); setShown(STEP); }}>Knock-on · {count((p) => p.cause === "KNOCK_ON")}</Chip>
          </div>
          <div className="-mx-2 mt-5 overflow-x-auto sm:-mx-3">
            <table className="w-full min-w-[34rem] text-sm">
              <thead><tr>
                <th className={th}>Payment</th><th className={`${th} text-right`}>Amount</th><th className={th}>Change</th>
                <th className={`${th} hidden sm:table-cell`}>Cause</th><th className={th}>Baseline → disrupted</th>
              </tr></thead>
              <tbody>
                {page.rows.map((p) => (
                  <tr key={p.payment_id} className="border-t border-ink/[0.07] align-top transition-colors hover:bg-sage/30">
                    <td className="px-3 py-3"><span className="block font-mono text-[12.5px] font-semibold">{p.external_ref}</span>
                      {p.blocking_reason && <span className="mt-0.5 block max-w-[22rem] text-[11.5px] leading-snug text-ink/50">{p.blocking_reason}</span>}</td>
                    <td className="tnum whitespace-nowrap px-3 py-3 text-right text-[13px] font-semibold">{formatMinor(p.amount_minor)}</td>
                    <td className="px-3 py-3"><span className={`inline-flex whitespace-nowrap rounded-full px-2.5 py-1 text-[11px] font-semibold ${CHANGE_STYLE[p.change]}`}>{CHANGE_LABEL[p.change]}</span>
                      <span className="mt-1 block text-[11px] text-ink/50 sm:hidden">{p.cause === "TARGETED" ? "Targeted" : "Knock-on"}</span></td>
                    <td className="hidden px-3 py-3 sm:table-cell"><span className={`rounded-md px-2 py-0.5 text-[11px] font-semibold ${p.cause === "TARGETED" ? "bg-ink text-white" : "bg-sage/60 text-ink/70"}`}>{p.cause === "TARGETED" ? "Targeted" : "Knock-on"}</span></td>
                    <td className="px-3 py-3"><span className="flex flex-wrap items-center gap-1.5 text-[12px]">
                      <StatusPill status={p.baseline_status} />{p.baseline_slot !== null && <span className="text-ink/50">slot {p.baseline_slot}</span>}
                      <span className="text-ink/30" aria-hidden>→</span>
                      <StatusPill status={p.disrupted_status} />{p.disrupted_slot !== null && <span className="text-ink/50">slot {p.disrupted_slot}</span>}
                    </span></td>
                  </tr>
                ))}
              </tbody>
            </table>
            {rows.length === 0 && <div className="px-3 pt-4"><Empty text="No payment matches these filters." /></div>}
          </div>
          <div className="mt-4 flex items-center justify-between text-xs text-ink/50">
            <span>Showing {page.rows.length} of {rows.length}</span>
            {page.more > 0 && <button type="button" onClick={() => setShown(shown + STEP)} className="rounded-full bg-ink px-4 py-2 text-xs font-semibold text-white transition-colors hover:bg-olive">Show {page.more} more</button>}
          </div>
        </>
      )}
    </Card>
  );
}

/** Phase 5 graph reachability. Deliberately styled apart from the confirmed results above. */
export function ExposurePanel({ sim, refOf }: { sim: Simulation; refOf: (id: string) => string }) {
  const x = sim.potential_exposure;
  return (
    <section className="min-w-0 rounded-[26px] border-2 border-dashed border-[#e0a458]/70 bg-[#fdf8ec] p-5 sm:p-7">
      <div className="flex items-start justify-between gap-4">
        <div className="min-w-0">
          <h2 className="text-[17px] font-semibold leading-tight tracking-tight text-[#6f4a10]">Potential exposure</h2>
          <p className="mt-1 text-[13px] text-[#6f4a10]/80">From the Phase 5 graph analysis. Not simulated, not confirmed.</p>
        </div>
        <span className="rounded-md border border-[#e0a458]/60 bg-[#fbf1dd] px-2 py-0.5 text-[10.5px] font-bold uppercase tracking-wider text-[#8a5a12]">Potential only</span>
      </div>
      <div className="mt-5">
        {!x ? (
          <p className="rounded-2xl border border-dashed border-[#e0a458]/60 px-5 py-6 text-center text-sm text-[#6f4a10]/80">
            Potential exposure is reported only when a payment delay or failure is part of the scenario. This one has none.
          </p>
        ) : (
          <>
            <p className="text-[13px] leading-relaxed text-[#6f4a10]">{x.disclaimer}</p>
            <ul className="mt-4 space-y-3">
              {x.by_trigger.map((t) => (
                <li key={t.payment_id} className="rounded-2xl border border-[#e0a458]/40 bg-white/70 px-4 py-3">
                  <p className="text-[13px]"><span className="font-mono font-semibold">{refOf(t.payment_id)}</span> is delayed or failed. Payments that <i>could</i> be exposed through the payment graph: <b className="tnum">{t.exposed_payment_ids.length}</b></p>
                  {t.exposed_payment_ids.length > 0 && (
                    <p className="mt-1.5 flex flex-wrap gap-1.5">{t.exposed_payment_ids.slice(0, 12).map((id) => <span key={id} className="rounded-md bg-[#f6e3c4] px-1.5 py-0.5 font-mono text-[11px] text-[#6f4a10]">{refOf(id)}</span>)}
                      {t.exposed_payment_ids.length > 12 && <span className="text-[11.5px] text-[#6f4a10]/70">and {t.exposed_payment_ids.length - 12} more</span>}</p>
                  )}
                </li>
              ))}
            </ul>
            <dl className="mt-4 grid gap-3 sm:grid-cols-3">
              <Overlap k="Exposed and confirmed" v={x.overlap_with_confirmed.both.length} note="in both lists" />
              <Overlap k="Exposed, not confirmed" v={x.overlap_with_confirmed.exposed_not_confirmed.length} note="the graph reaches them; the simulation shows no change" />
              <Overlap k="Confirmed, not exposed" v={x.overlap_with_confirmed.confirmed_not_exposed.length} note="changed, but not reachable from the trigger" />
            </dl>
          </>
        )}
      </div>
    </section>
  );
}

function Overlap({ k, v, note }: { k: string; v: number; note: string }) {
  return <div className="rounded-2xl border border-[#e0a458]/40 bg-white/70 px-4 py-3"><dt className="text-[11px] text-[#6f4a10]/80">{k}</dt><dd className="tnum mt-1 text-[22px] font-semibold text-[#6f4a10]">{v}</dd><p className="mt-1 text-[11px] leading-snug text-[#6f4a10]/70">{note}</p></div>;
}

export function RunDetails({ view, scenarioName }: { view: ResultView; scenarioName: string }) {
  const s = view.simulation;
  const rows: [string, string][] = [
    ["Scenario", scenarioName],
    ["Strategy", view.strategy],
    ["Seed", String(s.seed)],
    ["Horizon", `${s.horizon_slots} slots of ${s.slot_minutes} minutes`],
    ["Disruptions", String(s.disruptions.length)],
    ["Snapshot taken", new Date(s.snapshot.as_of).toLocaleString("en-IN")],
    ["Snapshot contents", `${s.snapshot.bank_count} banks, ${s.snapshot.payment_count} open payments`],
    ["Engine", view.engine_version],
    ["Saved", new Date(view.completed_at).toLocaleString("en-IN")],
  ];
  return (
    <Card title="Run details" subtitle="Everything needed to reproduce this result">
      <dl className="grid gap-x-8 gap-y-3 sm:grid-cols-2">
        {rows.map(([k, v]) => <div key={k} className="flex items-baseline justify-between gap-4 text-[13px]"><dt className="text-ink/55">{k}</dt><dd className="tnum text-right font-semibold">{v}</dd></div>)}
      </dl>
      <dl className="mt-5 space-y-3 border-t border-ink/[0.08] pt-4 text-[12.5px]">
        <div><dt className="text-ink/55">Snapshot hash (SHA-256)</dt><dd className="mt-0.5 break-all font-mono text-[11.5px]">{s.snapshot.sha256}</dd></div>
        <div><dt className="text-ink/55">Result hash (SHA-256)</dt><dd className="mt-0.5 break-all font-mono text-[11.5px]">{view.result_hash}</dd></div>
      </dl>
      <p className="mt-4 text-xs leading-relaxed text-ink/50">{s.disclaimer}</p>
    </Card>
  );
}
