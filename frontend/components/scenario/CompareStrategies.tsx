"use client";

// Compare strategies (Phase 7): runs POST /scenarios/{id}/optimize and shows GET /scenarios/{id}/comparison.
// Every figure is read from the stored service answer; nothing is computed or filled in here.

import { useEffect, useState } from "react";
import { describeFailure, request, type Failure, type Readable } from "@/lib/http";
import { formatBasisPoints, formatMinor } from "@/lib/format";
import {
  barShares, dependencyProblem, milliSlots, notBestText, optimizeBody, orderedBlocks, requiredProblem,
  MAX_RECOVERY_PAYMENTS, OUTCOME_TEXT, STRATEGY_LABEL,
  type ComparisonResponse, type Dependency, type Outcome, type Required, type StrategyBlock,
} from "@/lib/recovery";
import { Card, Empty } from "@/components/dashboard/Card";
import { Chip, th } from "@/components/ui";
import { LoadingBlock, ProblemBanner } from "@/components/states";
import { field, type PaymentOption } from "@/components/scenario/DisruptionForm";

type ScenarioRef = { id: string; horizon_slots: number; slot_minutes: number };
type Problem = { readable: Readable; key: number };

const OUTCOME_TONE: Record<Outcome, string> = {
  COMPLETED: "bg-sage/60 text-ink/75", OPTIMAL: "bg-lime-soft text-olive", FEASIBLE: "bg-[#fbf1dd] text-[#8a5a12]",
  INFEASIBLE: "bg-[#f8e1da] text-clay", NO_SOLUTION_FOUND: "bg-[#f8e1da] text-clay",
};
const BAR_COLOR: Record<string, string> = { FIFO: "#a9b88f", PRIORITY: "#8c9f82", FEASIBLE_FIRST: "#e0a458", CP_SAT: "#4ecb06" };

type ChartKey = "objective" | "settled" | "peak" | "avgDelay";
const CHARTS: { key: ChartKey; label: string; better: string; value: (b: StrategyBlock) => number | null; text: (b: StrategyBlock) => string }[] = [
  { key: "objective", label: "Objective", better: "lower is better", value: (b) => b.objective?.total ?? null, text: (b) => (b.objective ? b.objective.total.toLocaleString("en-IN") : "no schedule") },
  { key: "settled", label: "Settled", better: "higher is better", value: (b) => b.metrics?.settled_count ?? null, text: (b) => (b.metrics ? String(b.metrics.settled_count) : "no schedule") },
  { key: "peak", label: "Peak liquidity", better: "lower is better", value: (b) => b.metrics?.peak_liquidity_requirement_minor ?? null, text: (b) => (b.metrics ? formatMinor(b.metrics.peak_liquidity_requirement_minor) : "no schedule") },
  { key: "avgDelay", label: "Average delay", better: "lower is better", value: (b) => b.metrics?.average_delay_milli_slots ?? null, text: (b) => (b.metrics?.average_delay_milli_slots != null ? `${milliSlots(b.metrics.average_delay_milli_slots)} slots` : "—") },
];

export function CompareStrategies({ scenario, payments, refOf, onSaved }: {
  scenario: ScenarioRef | null; payments: PaymentOption[]; refOf: (id: string) => string; onSaved: () => void;
}) {
  const [data, setData] = useState<ComparisonResponse | null>(null);
  const [loading, setLoading] = useState(scenario !== null); // a new scenario remounts this (key), so state starts clean
  const [running, setRunning] = useState(false);
  const [elapsed, setElapsed] = useState(0);
  const [problem, setProblem] = useState<Problem | null>(null);
  const [chart, setChart] = useState<ChartKey>("objective");
  const [deps, setDeps] = useState<Dependency[]>([]);
  const [reqs, setReqs] = useState<Required[]>([]);
  const id = scenario?.id ?? null;

  const fail = (f: Failure) => setProblem((p) => ({ readable: describeFailure(f), key: (p?.key ?? 0) + 1 }));

  // Load the latest stored comparison whenever another scenario is shown. 404 means none is stored yet.
  useEffect(() => {
    if (!id) return;
    const ctl = new AbortController();
    void request<ComparisonResponse>("GET", `/scenarios/${id}/comparison`, undefined, { signal: ctl.signal }).then((res) => {
      if (ctl.signal.aborted) return;
      setLoading(false);
      if (res.ok) setData(res.body);
      else if (!(res.failure.kind === "http" && res.failure.status === 404)) fail(res.failure);
    });
    return () => ctl.abort();
  }, [id]);

  useEffect(() => {
    if (!running) return;
    const t = setInterval(() => setElapsed((s) => s + 1), 1000);
    return () => { clearInterval(t); setElapsed(0); };
  }, [running]);

  const optimize = async () => {
    if (!id) return;
    setRunning(true); setProblem(null);
    const res = await request<ComparisonResponse>("POST", `/scenarios/${id}/optimize`, optimizeBody({ dependencies: deps, required: reqs }));
    setRunning(false);
    if (!res.ok) { fail(res.failure); return; }
    setData(res.body);
    onSaved();
  };

  const blocks = data ? orderedBlocks(data.recovery) : null;

  return (
    <Card title="Compare strategies" subtitle={`FIFO, Priority, Feasible first and the CP-SAT optimizer on the disrupted timeline · at most ${MAX_RECOVERY_PAYMENTS} payments that can settle`}>
      {!scenario ? <Empty text="Create or open a scenario to compare recovery strategies." /> : (
        <>
          <RecoveryInputs payments={payments} horizon={scenario.horizon_slots} deps={deps} setDeps={setDeps} reqs={reqs} setReqs={setReqs} refOf={refOf} disabled={running} />
          <div className="mt-5 flex flex-wrap items-center gap-3">
            <button type="button" disabled={running || loading} onClick={() => void optimize()}
              className="inline-flex items-center gap-2 rounded-full bg-lime px-6 py-3 text-[14px] font-bold text-ink shadow-[0_10px_22px_-12px_rgba(78,203,6,0.9)] transition-all hover:brightness-95 disabled:opacity-50">
              {running ? "Optimizing…" : data ? "Run again" : "Compare strategies"}
            </button>
            <p className="text-xs text-ink/50">Runs all four on the server and saves the result. The same settings again replay it and compare hashes. The scenario&apos;s disruptions lock once a result is saved.</p>
          </div>
          {running && <div className="mt-4"><LoadingBlock text={`Solving on the server… ${elapsed} s. The optimizer stops within 15 s.`} /></div>}
          {loading && <div className="mt-4"><LoadingBlock text="Loading the saved comparison…" /></div>}
          {problem && <div className="mt-4"><ProblemBanner problem={problem.readable} problemKey={problem.key} onRetry={problem.readable.action === "retry" ? () => void optimize() : undefined} /></div>}
          {!loading && !running && !data && !problem && <div className="mt-5"><Empty text="No comparison is saved for this scenario yet." /></div>}
          {data && !blocks && <p className="mt-4 text-[13px] text-clay">The comparison does not hold the four expected strategies, so it is not shown.</p>}
          {data && blocks && <Results data={data} blocks={blocks} chart={chart} setChart={setChart} refOf={refOf} />}
        </>
      )}
    </Card>
  );
}

function Results({ data, blocks, chart, setChart, refOf }: {
  data: ComparisonResponse; blocks: StrategyBlock[]; chart: ChartKey; setChart: (k: ChartKey) => void; refOf: (id: string) => string;
}) {
  const cmp = data.recovery.comparison;
  const cp = blocks[3];
  const best = cmp.best_by_objective;
  return (
    <div className="mt-6 space-y-5">
      {data.saved !== undefined && (
        <p role="status" className="text-[13px] text-olive">
          {data.saved ? "Saved as a new comparison." : data.replay?.matches ? "Replay matches: the same result hash was reproduced, nothing new saved." : "Read back."}
        </p>
      )}
      <div className="grid gap-4 md:grid-cols-2">
        <div className="rounded-2xl border border-ink/[0.08] bg-white p-4">
          <p className="text-[11px] font-semibold uppercase tracking-[0.14em] text-ink/45">Best by objective</p>
          {best ? (
            <p className="mt-2 text-[15px] font-semibold">{best.strategies.map((s) => STRATEGY_LABEL[s]).join(", ")} <span className="tnum text-ink/55">· objective {best.objective_total.toLocaleString("en-IN")}</span></p>
          ) : <p className="mt-2 text-[14px] font-semibold text-clay">None: no strategy has a schedule that meets every requirement.</p>}
          <p className="mt-1 text-[12px] text-ink/50">Lowest objective among strategies with a schedule that meets every requirement. {best && best.strategies.length > 1 ? "Ties are listed together." : ""}</p>
        </div>
        <div className="rounded-2xl border border-ink/[0.08] bg-white p-4">
          <p className="text-[11px] font-semibold uppercase tracking-[0.14em] text-ink/45">Optimizer outcome</p>
          <p className="mt-2"><OutcomePill outcome={cp.outcome} /></p>
          {cp.solver && <p className="tnum mt-2 text-[12px] text-ink/50">Solver {cp.solver.status} · gap {cp.solver.gap ?? "—"} · {cp.solver.deterministic_time_milli} ms deterministic time · {data.runtime_ms.CP_SAT ?? "—"} ms wall clock</p>}
        </div>
      </div>

      {(!cmp.optimizer_is_best || cmp.optimizer_not_best.length > 0) && (
        <div role="alert" className="rounded-2xl border border-[#e0a458]/60 bg-[#fbf1dd] px-4 py-3 text-[13px] leading-relaxed text-[#6f4a10]">
          <p className="font-semibold">{cmp.optimizer_is_best ? "The optimizer is best by objective, but not on every measure." : "The optimizer is NOT the best strategy here."}</p>
          <ul className="mt-1 list-disc space-y-1 pl-5">{cmp.optimizer_not_best.map((n, i) => <li key={i}>{notBestText(n)}</li>)}</ul>
        </div>
      )}
      {cmp.optimizer_notes.length > 0 && (
        <ul className="space-y-1 rounded-2xl bg-sage/40 px-4 py-3 text-[12.5px] text-ink/70">{cmp.optimizer_notes.map((n) => <li key={n.kind}><b>{n.kind.replaceAll("_", " ").toLowerCase()}:</b> {n.message}</li>)}</ul>
      )}

      {blocks.filter((b) => b.outcome === "INFEASIBLE" || b.outcome === "NO_SOLUTION_FOUND").map((b) => <Blocking key={b.strategy} block={b} />)}

      <MetricsTable blocks={blocks} runtime={data.runtime_ms} bestNames={best?.strategies ?? []} />
      <BarChart blocks={blocks} chart={chart} setChart={setChart} />
      <Unmet blocks={blocks} refOf={refOf} />

      <dl className="grid gap-1 text-[11.5px] text-ink/50 sm:grid-cols-2">
        <div><dt className="inline">Run </dt><dd className="inline font-mono">{data.run_id}</dd></div>
        <div><dt className="inline">Saved </dt><dd className="inline">{new Date(data.completed_at).toLocaleString("en-IN")}</dd></div>
        <div className="sm:col-span-2"><dt className="inline">Result hash </dt><dd className="inline break-all font-mono">{data.result_hash}</dd></div>
        <div className="sm:col-span-2"><dt className="inline">Engine </dt><dd className="inline font-mono">{data.engine_version}</dd> · {data.recovery.problem.eligible_count} payments could settle</div>
      </dl>
      <p className="text-[11.5px] leading-relaxed text-ink/45">{data.recovery.disclaimer} Runtime is wall clock on this server: it varies by machine and is not part of the result hash.</p>
    </div>
  );
}

function OutcomePill({ outcome }: { outcome: Outcome }) {
  return <span className={`inline-block rounded-full px-3 py-1 text-[11.5px] font-bold ${OUTCOME_TONE[outcome]}`}>{OUTCOME_TEXT[outcome]}</span>;
}

function MetricsTable({ blocks, runtime, bestNames }: { blocks: StrategyBlock[]; runtime: ComparisonResponse["runtime_ms"]; bestNames: string[] }) {
  const cell = (b: StrategyBlock, f: (m: NonNullable<StrategyBlock["metrics"]>) => string) => (b.metrics ? f(b.metrics) : "—");
  const rows: [string, (b: StrategyBlock) => string][] = [
    ["Outcome", (b) => OUTCOME_TEXT[b.outcome].split(":")[0]],
    ["Settled", (b) => cell(b, (m) => String(m.settled_count))],
    ["Unsettled", (b) => cell(b, (m) => String(m.unsettled_count))],
    ["Completion", (b) => cell(b, (m) => formatBasisPoints(m.completion_basis_points))],
    ["Average delay (slots)", (b) => cell(b, (m) => milliSlots(m.average_delay_milli_slots))],
    ["Maximum delay (slots)", (b) => cell(b, (m) => (m.max_delay_slots === null ? "—" : String(m.max_delay_slots)))],
    ["Peak liquidity", (b) => cell(b, (m) => formatMinor(m.peak_liquidity_requirement_minor))],
    ["Priority-weighted lateness", (b) => cell(b, (m) => String(m.priority_weighted_lateness))],
    ["Recovery time", (b) => cell(b, (m) => (m.recovery_minutes === null ? "—" : `${m.recovery_slots} slots · ${m.recovery_minutes} min`))],
    ["Optimizer runtime", (b) => (runtime[b.strategy] === undefined ? "—" : `${runtime[b.strategy]} ms`)],
    ["Objective", (b) => (b.objective ? b.objective.total.toLocaleString("en-IN") : "no schedule")],
    ["Meets requirements", (b) => (b.requirements_met === null ? "—" : b.requirements_met ? "yes" : "no")],
  ];
  return (
    <div className="-mx-2 overflow-x-auto sm:-mx-3">
      <table className="w-full min-w-[40rem] text-sm">
        <thead><tr><th className={th}>Measure</th>{blocks.map((b) => <th key={b.strategy} className={`${th} text-right`}>{STRATEGY_LABEL[b.strategy]}{bestNames.includes(b.strategy) ? " ★" : ""}</th>)}</tr></thead>
        <tbody>
          {rows.map(([label, f]) => (
            <tr key={label} className="border-t border-ink/[0.07]">
              <td className="px-3 py-2.5 text-ink/60">{label}</td>
              {blocks.map((b) => <td key={b.strategy} className={`tnum whitespace-nowrap px-3 py-2.5 text-right ${label === "Objective" ? "font-semibold" : ""}`}>{f(b)}</td>)}
            </tr>
          ))}
        </tbody>
      </table>
      <p className="px-3 pt-2 text-[11.5px] text-ink/45">★ best by objective. Runtime for the heuristics is how long their replay took. Objective = weighted delay + lateness + liquidity + unsettled cost (lower is better).</p>
    </div>
  );
}

function BarChart({ blocks, chart, setChart }: { blocks: StrategyBlock[]; chart: ChartKey; setChart: (k: ChartKey) => void }) {
  const c = CHARTS.find((x) => x.key === chart)!;
  const shares = barShares(blocks.map(c.value));
  const rowH = 34, labelW = 130, barW = 420, valueW = 150, width = labelW + barW + valueW;
  return (
    <div className="rounded-2xl border border-ink/[0.08] bg-white p-4">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div role="radiogroup" aria-label="Chart measure" className="flex flex-wrap gap-2">{CHARTS.map((x) => <Chip key={x.key} active={chart === x.key} onClick={() => setChart(x.key)}>{x.label}</Chip>)}</div>
        <span className="text-[11.5px] text-ink/45">{c.better}</span>
      </div>
      <svg viewBox={`0 0 ${width} ${rowH * blocks.length + 8}`} className="mt-4 w-full" role="img" aria-label={`${c.label} by strategy`}>
        {blocks.map((b, i) => {
          const y = i * rowH + 4, w = Math.max((barW * shares[i]) / 10000, c.value(b) === null ? 0 : 2);
          return (
            <g key={b.strategy}>
              <text x={0} y={y + 18} fontSize="13" fill="#0209077a">{STRATEGY_LABEL[b.strategy]}</text>
              <rect x={labelW} y={y + 4} width={barW} height={20} rx={6} fill="#0209070d" />
              <rect x={labelW} y={y + 4} width={w} height={20} rx={6} fill={BAR_COLOR[b.strategy]}><title>{`${STRATEGY_LABEL[b.strategy]}: ${c.text(b)}`}</title></rect>
              <text x={labelW + barW + 10} y={y + 18} fontSize="13" fontWeight="600" fill="#020907">{c.text(b)}</text>
            </g>
          );
        })}
      </svg>
    </div>
  );
}

function Blocking({ block }: { block: StrategyBlock }) {
  const ex = block.explanation;
  return (
    <div className="rounded-2xl border border-clay/30 bg-[#fbeee9] px-4 py-3.5 text-[13px] leading-relaxed text-ink/80">
      <p className="font-semibold text-clay">{STRATEGY_LABEL[block.strategy]}: {OUTCOME_TEXT[block.outcome]}</p>
      {!ex ? (
        <p className="mt-1">{block.outcome === "NO_SOLUTION_FOUND" ? "The optimizer used its whole budget without finding a schedule or proving that none exists. Try fewer requirements, or a smaller scenario." : "No explanation was returned."}</p>
      ) : (
        <>
          <p className="mt-1">{ex.summary}</p>
          {ex.static_findings.length > 0 && <><p className="mt-2 text-[12px] font-semibold text-ink/60">Each of these alone makes it impossible</p><ul className="list-disc pl-5">{ex.static_findings.map((f, i) => <li key={i}>{f.message}</li>)}</ul></>}
          {ex.relaxations.length > 0 && (
            <><p className="mt-2 text-[12px] font-semibold text-ink/60">Blocking constraints{ex.conflict_minimal ? " (a minimal set)" : ""}</p>
              <ul className="list-disc pl-5">{ex.relaxations.map((r, i) => (
                <li key={i}>{r.message} <span className="text-ink/55">{r.feasible_without_it === true ? "Dropping only this one would make it feasible." : r.feasible_without_it === false ? "Dropping only this one is not enough." : "Not checked (budget ran out)."}</span></li>
              ))}</ul></>
          )}
          <p className="mt-2 text-[11.5px] text-ink/50">{ex.note}</p>
        </>
      )}
    </div>
  );
}

function Unmet({ blocks, refOf }: { blocks: StrategyBlock[]; refOf: (id: string) => string }) {
  const list = blocks.filter((b) => b.unmet_requirements.length > 0);
  if (list.length === 0) return null;
  return (
    <div className="rounded-2xl bg-sage/30 px-4 py-3 text-[12.5px] text-ink/70">
      <p className="font-semibold">Requirements a strategy did not meet</p>
      <ul className="mt-1 list-disc pl-5">
        {list.flatMap((b) => b.unmet_requirements.map((u, i) => (
          <li key={`${b.strategy}-${i}`}>{STRATEGY_LABEL[b.strategy]}: {typeof u.payment_id === "string" ? refOf(u.payment_id) : "a payment"}{typeof u.by_slot === "number" ? ` by slot ${u.by_slot}` : ""}{typeof u.reason === "string" ? ` (${u.reason})` : ""}</li>
        )))}
      </ul>
    </div>
  );
}

function RecoveryInputs({ payments, horizon, deps, setDeps, reqs, setReqs, refOf, disabled }: {
  payments: PaymentOption[]; horizon: number; deps: Dependency[]; setDeps: (d: Dependency[]) => void;
  reqs: Required[]; setReqs: (r: Required[]) => void; refOf: (id: string) => string; disabled: boolean;
}) {
  const [after, setAfter] = useState(""), [before, setBefore] = useState(""), [reqId, setReqId] = useState(""), [bySlot, setBySlot] = useState("");
  const [err, setErr] = useState("");
  const addDep = () => {
    const d = { payment_id: after, depends_on_payment_id: before };
    const p = dependencyProblem(deps, d);
    setErr(p ?? ""); if (!p) { setDeps([...deps, d]); setAfter(""); setBefore(""); }
  };
  const addReq = () => {
    const p = requiredProblem(reqs, reqId, bySlot, horizon);
    setErr(p ?? ""); if (!p) { setReqs([...reqs, bySlot.trim() === "" ? { payment_id: reqId } : { payment_id: reqId, by_slot: Number(bySlot) }]); setReqId(""); setBySlot(""); }
  };
  const opts = payments.map((p) => <option key={p.id} value={p.id}>{p.label}</option>);
  return (
    <details className="rounded-2xl border border-ink/[0.08] bg-white p-4">
      <summary className="cursor-pointer text-[13px] font-semibold">Optional: dependencies and required payments ({deps.length + reqs.length})</summary>
      <p className="mt-2 text-[12px] text-ink/50">The payment lists are waiting payments from live data; the server checks each against the snapshot.</p>
      <div className="mt-3 grid gap-3 md:grid-cols-[1fr_1fr_auto] md:items-end">
        <label className="text-[12px] font-semibold text-ink/60">This payment…<select className={`${field} mt-1.5`} value={after} disabled={disabled} onChange={(e) => setAfter(e.target.value)}><option value="">Choose</option>{opts}</select></label>
        <label className="text-[12px] font-semibold text-ink/60">…settles only after<select className={`${field} mt-1.5`} value={before} disabled={disabled} onChange={(e) => setBefore(e.target.value)}><option value="">Choose</option>{opts}</select></label>
        <button type="button" disabled={disabled} onClick={addDep} className="rounded-full border border-ink/15 bg-white px-4 py-2.5 text-xs font-semibold hover:bg-sage/40 disabled:opacity-40">Add dependency</button>
      </div>
      <div className="mt-3 grid gap-3 md:grid-cols-[2fr_1fr_auto] md:items-end">
        <label className="text-[12px] font-semibold text-ink/60">Required payment<select className={`${field} mt-1.5`} value={reqId} disabled={disabled} onChange={(e) => setReqId(e.target.value)}><option value="">Choose</option>{opts}</select></label>
        <label className="text-[12px] font-semibold text-ink/60">By slot (empty = horizon)<input inputMode="numeric" className={`${field} mt-1.5`} value={bySlot} disabled={disabled} onChange={(e) => setBySlot(e.target.value)} /></label>
        <button type="button" disabled={disabled} onClick={addReq} className="rounded-full border border-ink/15 bg-white px-4 py-2.5 text-xs font-semibold hover:bg-sage/40 disabled:opacity-40">Add required</button>
      </div>
      {err && <p role="alert" className="mt-2 text-[12px] font-medium text-clay">{err}</p>}
      {(deps.length > 0 || reqs.length > 0) && (
        <ul className="mt-3 divide-y divide-ink/[0.07] text-[12.5px]">
          {deps.map((d, i) => <li key={`d${i}`} className="flex items-center justify-between gap-3 py-2"><span>{refOf(d.payment_id)} after {refOf(d.depends_on_payment_id)}</span><button type="button" disabled={disabled} className="text-xs font-semibold text-clay disabled:opacity-40" onClick={() => setDeps(deps.filter((_, j) => j !== i))}>Remove</button></li>)}
          {reqs.map((r, i) => <li key={`r${i}`} className="flex items-center justify-between gap-3 py-2"><span>{refOf(r.payment_id)} must settle {r.by_slot === undefined ? "within the horizon" : `by slot ${r.by_slot}`}</span><button type="button" disabled={disabled} className="text-xs font-semibold text-clay disabled:opacity-40" onClick={() => setReqs(reqs.filter((_, j) => j !== i))}>Remove</button></li>)}
        </ul>
      )}
    </details>
  );
}
