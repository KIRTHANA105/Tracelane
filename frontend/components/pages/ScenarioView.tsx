"use client";

import { useEffect, useMemo, useState } from "react";
import { dataOf, useLive } from "@/lib/live";
import { formatMinor } from "@/lib/format";
import { describeFailure, request, type Failure, type FieldError, type Readable } from "@/lib/http";
import { useResource } from "@/lib/useResource";
import {
  canAdd, checkScenarioForm, STRATEGIES, TYPE_LABEL,
  type Disruption, type DisruptionType, type Replay, type ResultView, type Scenario, type Simulation, type Strategy,
} from "@/lib/scenario";
import { Card, Empty } from "@/components/dashboard/Card";
import { LiveBadge, Notice, Page, Chip } from "@/components/ui";
import { LoadingBlock, ProblemBanner } from "@/components/states";
import { DisruptionFormView, DisruptionTypePicker, field, type BankOption, type PaymentOption } from "@/components/scenario/DisruptionForm";
import { CompareStrategies } from "@/components/scenario/CompareStrategies";
import { AffectedList, BeforeAfter, ExposurePanel, ImpactSummary, RunDetails } from "@/components/scenario/ResultPanels";

type Busy = "create" | "add" | "run" | "replay" | "copy" | "open" | null;
type Problem = { readable: Readable; key: number };

type AnalyzeResponse = {
  scenario_id: string; saved: boolean; result_id: string; strategy: Strategy; result_hash: string;
  engine_version: string; completed_at: string; replay: Replay | null; simulation: Simulation;
};
type StoredResponse = Scenario & {
  result?: { result_id: string; strategy: Strategy; result_hash: string; engine_version: string; completed_at: string; simulation: Simulation };
};

const SNAPSHOT_NOTE = "Creating a scenario stores one snapshot of the real data. Snapshots are never deleted (limit 1,000), so create a scenario when you mean to use it.";

export function ScenarioView() {
  const live = useLive({ banks: true, accounts: true, payments: true });
  const recent = useResource<{ data: Scenario[] }>("/scenarios?limit=10", (d) => d.data.length === 0);

  const [form, setForm] = useState({ name: "What-if scenario", seed: "42", horizon: "10", slotMinutes: "60" });
  const [formErrors, setFormErrors] = useState<Record<string, string>>({});
  const [scenario, setScenario] = useState<Scenario | null>(null);
  const [view, setView] = useState<ResultView | null>(null);
  const [strategy, setStrategy] = useState<Strategy>("FIFO");
  const [type, setType] = useState<DisruptionType>("LIQUIDITY_SHOCK");
  const [busy, setBusy] = useState<Busy>(null);
  const [problem, setProblem] = useState<Problem | null>(null);
  const [serverFields, setServerFields] = useState<FieldError[]>([]);
  const [elapsed, setElapsed] = useState(0);
  const [pending, setPending] = useState<(() => void) | null>(null);

  useEffect(() => {
    if (busy !== "run" && busy !== "replay") return;
    const id = setInterval(() => setElapsed((s) => s + 1), 1000);
    return () => { clearInterval(id); setElapsed(0); };
  }, [busy]);

  const fail = (f: Failure, retry?: () => void) => {
    const readable = describeFailure(f);
    setProblem((p) => ({ readable, key: (p?.key ?? 0) + 1 }));
    setServerFields(readable.fields);
    setPending(retry ? () => retry : null);
  };
  const clear = () => { setProblem(null); setServerFields([]); setPending(null); };

  // ---- Names for ids, from the live lists (display only) ----
  const banks = dataOf(live.banks), accounts = dataOf(live.accounts), payments = dataOf(live.payments);
  const codes = useMemo(() => new Map((banks ?? []).map((b) => [b.id, b.bank_code])), [banks]);
  const refs = useMemo(() => new Map((payments ?? []).map((p) => [p.id, p.external_ref])), [payments]);
  const refOf = (id: string): string => {
    const known = refs.get(id) ?? view?.simulation.affected.payments.find((p) => p.payment_id === id)?.external_ref
      ?? view?.simulation.generated_payments.find((p) => p.payment_id === id)?.external_ref;
    return known ?? `#${id.slice(0, 8)}`;
  };

  const bankOptions = useMemo<BankOption[]>(() => {
    const balance = new Map((accounts ?? []).filter((a) => a.kind === "PARTICIPANT").map((a) => [a.bank_id, a.available_balance_minor]));
    return (banks ?? []).filter((b) => !b.is_system && balance.has(b.id))
      .map((b) => ({ id: b.id, label: `${b.bank_code} · ${b.name.replace("Simulated ", "")}`, available: balance.get(b.id) ?? null, active: b.status === "ACTIVE" }));
  }, [banks, accounts]);

  // The snapshot's own contents are not exposed by the API, so these lists are a best-effort hint from live data:
  // payments that were created before the snapshot and still wait. The server checks each one against the snapshot.
  const paymentOptions = useMemo<PaymentOption[]>(() => {
    if (!scenario || !payments) return [];
    const taken = new Set(scenario.disruptions.flatMap((d) => (d.payment_id ? [d.payment_id] : [])));
    const asOf = Date.parse(scenario.snapshot.as_of);
    return payments.filter((p) => (p.status === "QUEUED" || p.status === "DELAYED") && Date.parse(p.created_at) <= asOf && !taken.has(p.id))
      .map((p) => ({ id: p.id, label: `${p.external_ref} · ${codes.get(p.payer_bank_id) ?? "?"} → ${codes.get(p.payee_bank_id) ?? "?"} · ${formatMinor(p.amount_minor)}` }));
  }, [scenario, payments, codes]);

  const describe = (d: Disruption): string => {
    switch (d.type) {
      case "PAYMENT_DELAY": return `Delay ${refOf(d.payment_id ?? "")} by ${d.delay_slots} slot${d.delay_slots === 1 ? "" : "s"}`;
      case "PAYMENT_FAILURE": return `Fail ${refOf(d.payment_id ?? "")}`;
      case "LIQUIDITY_SHOCK": return `${codes.get(d.bank_id ?? "") ?? "Bank"} loses ${formatMinor(d.amount_minor ?? 0)}`;
      case "BANK_OUTAGE": return `${codes.get(d.bank_id ?? "") ?? "Bank"} offline for ${d.duration_slots} slot${d.duration_slots === 1 ? "" : "s"}`;
      case "INCREASED_VOLUME": return `${d.count} extra payments of ${formatMinor(d.min_amount_minor ?? 0)} to ${formatMinor(d.max_amount_minor ?? 0)} over ${d.spread_slots} slot${d.spread_slots === 1 ? "" : "s"}`;
    }
  };

  // ---- Actions ----
  const createScenario = async (opts: { snapshotId?: string; name?: string } = {}): Promise<Scenario | null> => {
    const checked = checkScenarioForm(form);
    if (!checked.ok) { setFormErrors(checked.errors); return null; }
    setFormErrors({});
    setBusy("create"); clear();
    const body = { ...checked.value, ...(opts.name ? { name: opts.name } : {}), ...(opts.snapshotId ? { base_snapshot_id: opts.snapshotId } : {}) };
    const res = await request<Scenario>("POST", "/scenarios", body);
    setBusy(null);
    if (!res.ok) { fail(res.failure); return null; }
    setScenario(res.body); setView(null);
    recent.reload();
    return res.body;
  };

  const addDisruption = async (d: Disruption) => {
    if (!scenario) return;
    setBusy("add"); clear();
    const res = await request<Scenario>("POST", `/scenarios/${scenario.id}/disruptions`, d);
    setBusy(null);
    if (!res.ok) { fail(res.failure); return; }
    setScenario(res.body);
  };

  const analyze = async (which: "run" | "replay") => {
    if (!scenario) return;
    setBusy(which); clear();
    const res = await request<AnalyzeResponse>("POST", `/scenarios/${scenario.id}/analyze`, { strategy });
    if (!res.ok) { setBusy(null); fail(res.failure, () => void analyze(which)); return; }
    const a = res.body;
    setView({ result_id: a.result_id, strategy: a.strategy, result_hash: a.result_hash, engine_version: a.engine_version, completed_at: a.completed_at, saved: a.saved, replay: a.replay, simulation: a.simulation });
    const fresh = await request<Scenario>("GET", `/scenarios/${scenario.id}`);
    if (fresh.ok) setScenario(fresh.body);
    setBusy(null);
    recent.reload();
  };

  // After an optimize run: its first save locks the scenario, so read the scenario again.
  const refreshScenario = async () => {
    if (!scenario) return;
    const fresh = await request<Scenario>("GET", `/scenarios/${scenario.id}`);
    if (fresh.ok) setScenario(fresh.body);
    recent.reload();
  };

  const openScenario = async (id: string) => {
    setBusy("open"); clear();
    const res = await request<StoredResponse>("GET", `/scenarios/${id}`);
    if (!res.ok) { setBusy(null); fail(res.failure); return; }
    let sc: StoredResponse = res.body;
    const first = sc.results?.[0];
    if (first) {
      const stored = await request<StoredResponse>("GET", `/scenarios/${id}?strategy=${first.strategy}`);
      if (!stored.ok) { setBusy(null); setScenario(sc); setView(null); fail(stored.failure); return; }
      sc = stored.body;
    }
    setBusy(null);
    setScenario(sc);
    setStrategy(first?.strategy ?? "FIFO");
    setView(sc.result ? { ...sc.result, saved: null, replay: null } : null);
  };

  const copyScenario = async () => {
    if (!scenario) return;
    const source = scenario;
    setBusy("copy"); clear();
    const made = await request<Scenario>("POST", "/scenarios", {
      name: `${source.name} (copy)`.slice(0, 200), seed: source.seed, horizon_slots: source.horizon_slots, slot_minutes: source.slot_minutes, base_snapshot_id: source.snapshot.id,
    });
    if (!made.ok) { setBusy(null); fail(made.failure); return; }
    let current = made.body;
    for (const d of source.disruptions) {
      const added = await request<Scenario>("POST", `/scenarios/${current.id}/disruptions`, d);
      if (!added.ok) { setScenario(current); setView(null); setBusy(null); fail(added.failure); return; }
      current = added.body;
    }
    setScenario(current); setView(null); setBusy(null);
    recent.reload();
  };

  const locked = scenario?.config_locked ?? false;
  const addCheck = scenario ? canAdd(scenario.disruptions, locked) : { ok: false as const, reason: "Create a scenario first." };
  const hasResult = (s: Strategy) => view?.strategy === s || (scenario?.results ?? []).some((r) => r.strategy === s);
  const running = busy === "run" || busy === "replay";
  const text = (k: keyof typeof form) => (v: string) => { setForm((f) => ({ ...f, [k]: v })); setFormErrors((e) => ({ ...e, [k]: "" })); };

  return (
    <Page eyebrow="Scenario simulator" title="What-if scenarios" right={<LiveBadge live={live} />}
      summary="Disrupt a stored snapshot of the network, simulate it, and compare it with the same snapshot undisturbed.">
      <div className="mt-8">
        <Notice tone="info">
          <b>A simulation, not a prediction.</b> It runs on a stored snapshot and never changes the real banks, balances or payments.
          The same snapshot, disruptions and seed always give the same result. {SNAPSHOT_NOTE}
        </Notice>
      </div>

      {problem && (
        <div className="mt-5">
          <ProblemBanner problem={problem.readable} problemKey={problem.key} onRetry={pending ?? undefined} onNewScenario={() => void copyScenario()} />
        </div>
      )}

      <div className="mt-5 grid grid-cols-1 items-start gap-5 lg:grid-cols-12">
        <Card className="lg:col-span-4" title="1 · Scenario" subtitle={scenario ? "Created on a stored snapshot" : "Name it, then take a snapshot"}>
          {scenario ? (
            <div>
              <p className="text-[15px] font-semibold">{scenario.name}</p>
              <dl className="mt-3 space-y-2.5 text-[13px]">
                <Line k="Seed" v={String(scenario.seed)} />
                <Line k="Horizon" v={`${scenario.horizon_slots} slots × ${scenario.slot_minutes} min`} />
                <Line k="Snapshot taken" v={new Date(scenario.snapshot.as_of).toLocaleString("en-IN")} />
                <Line k="Snapshot holds" v={`${scenario.snapshot.bank_count} banks, ${scenario.snapshot.payment_count} open payments`} />
                <Line k="Disruptions" v={`${scenario.disruptions.length} of 20`} />
                <Line k="Saved results" v={String(scenario.results_count)} />
              </dl>
              {locked && <p className="mt-3 rounded-xl bg-sage/40 px-3 py-2 text-[12px] leading-snug text-ink/70">Locked: its disruptions can no longer change.</p>}
              <div className="mt-4 flex flex-wrap gap-2">
                {locked && <button type="button" disabled={busy !== null} onClick={() => void copyScenario()} className="rounded-full bg-ink px-4 py-2 text-xs font-semibold text-white transition-colors hover:bg-olive disabled:opacity-40">{busy === "copy" ? "Copying…" : "Copy to a new scenario"}</button>}
                <button type="button" disabled={busy !== null} onClick={() => { setScenario(null); setView(null); clear(); }} className="rounded-full border border-ink/15 bg-white px-4 py-2 text-xs font-semibold transition-colors hover:bg-sage/40 disabled:opacity-40">Start another</button>
              </div>
            </div>
          ) : (
            <form className="grid gap-4" noValidate onSubmit={(e) => { e.preventDefault(); void createScenario(); }}>
              <FormField label="Name" error={formErrors.name}><input className={field} value={form.name} onChange={(e) => text("name")(e.target.value)} maxLength={200} /></FormField>
              <FormField label="Random seed (whole number)" error={formErrors.seed}><input inputMode="numeric" className={field} value={form.seed} onChange={(e) => text("seed")(e.target.value)} /></FormField>
              <div className="grid grid-cols-2 gap-3">
                <FormField label="Horizon (slots)" error={formErrors.horizon}><input inputMode="numeric" className={field} value={form.horizon} onChange={(e) => text("horizon")(e.target.value)} /></FormField>
                <FormField label="Slot (minutes)" error={formErrors.slotMinutes}><input inputMode="numeric" className={field} value={form.slotMinutes} onChange={(e) => text("slotMinutes")(e.target.value)} /></FormField>
              </div>
              <button type="submit" disabled={busy !== null} className="inline-flex items-center justify-center gap-2 rounded-full bg-lime px-6 py-3 text-[14px] font-bold text-ink shadow-[0_10px_22px_-12px_rgba(78,203,6,0.9)] transition-all hover:brightness-95 disabled:opacity-50">
                {busy === "create" ? "Taking a snapshot…" : "Create scenario"}
              </button>
            </form>
          )}
        </Card>

        <Card className="lg:col-span-8" title="2 · Disruptions" subtitle="Add up to 20. Each is checked against the snapshot when added.">
          <DisruptionTypePicker type={type} onChange={(t) => { setType(t); setServerFields([]); }} />
          <div className="mt-6 border-t border-ink/[0.08] pt-5">
            {live.loading ? <LoadingBlock text="Loading banks and payments…" /> : (
              <DisruptionFormView key={type} type={type} horizon={scenario?.horizon_slots ?? (Number(form.horizon) || 10)}
                banks={bankOptions} payments={paymentOptions} busy={busy === "add"} serverFields={serverFields}
                disabledReason={addCheck.ok ? null : addCheck.reason} onAdd={(d) => void addDisruption(d)} />
            )}
            {scenario && paymentOptions.length > 0 && (type === "PAYMENT_DELAY" || type === "PAYMENT_FAILURE") && (
              <p className="mt-3 text-xs text-ink/45">The list shows payments that were waiting when the snapshot was taken. The server checks each one against the snapshot itself.</p>
            )}
          </div>
          <div className="mt-6 border-t border-ink/[0.08] pt-5">
            <p className="text-[11px] font-semibold uppercase tracking-[0.14em] text-ink/45">In this scenario</p>
            {scenario && scenario.disruptions.length > 0 ? (
              <ol className="mt-3 divide-y divide-ink/[0.07] text-[13px]">
                {scenario.disruptions.map((d, i) => (
                  <li key={i} className="flex items-baseline gap-3 py-2.5"><span className="tnum w-5 text-ink/40">{i + 1}</span>
                    <span className="w-32 shrink-0 text-[11.5px] font-semibold uppercase tracking-wide text-olive">{TYPE_LABEL[d.type]}</span><span className="min-w-0 break-words">{describe(d)}</span></li>
                ))}
              </ol>
            ) : <div className="mt-3"><Empty text={scenario ? "No disruption yet. With none, the disrupted run equals the baseline." : "Create a scenario to add disruptions."} /></div>}
          </div>
        </Card>
      </div>

      <div className="mt-5">
        <Card title="Run" subtitle="Simulate the scenario with a settlement strategy, then replay it to check it reproduces">
          <div className="flex flex-wrap items-center gap-3">
            <div role="radiogroup" aria-label="Settlement strategy" className="flex gap-2">
              {STRATEGIES.map((s) => <Chip key={s} active={strategy === s} onClick={() => setStrategy(s)}>{s}{hasResult(s) ? " ✓" : ""}</Chip>)}
            </div>
            <button type="button" disabled={!scenario || busy !== null || hasResult(strategy)} onClick={() => void analyze("run")}
              className="inline-flex items-center gap-2 rounded-full bg-lime px-6 py-3 text-[14px] font-bold text-ink shadow-[0_10px_22px_-12px_rgba(78,203,6,0.9)] transition-all hover:brightness-95 disabled:opacity-50">
              <svg width="14" height="14" viewBox="0 0 24 24" fill="currentColor" aria-hidden><path d="M7 4l13 8-13 8z" /></svg>{busy === "run" ? "Simulating…" : "Run simulation"}
            </button>
            <button type="button" disabled={!scenario || busy !== null || !hasResult(strategy)} onClick={() => void analyze("replay")}
              className="inline-flex items-center gap-2 rounded-full border border-ink/15 bg-white px-5 py-3 text-[14px] font-semibold transition-colors hover:bg-sage/40 disabled:opacity-40">
              {busy === "replay" ? "Replaying…" : "Replay"}
            </button>
          </div>
          <p className="mt-3 text-xs text-ink/50">
            {!scenario ? "Create a scenario first." : hasResult(strategy) ? `A ${strategy} result is saved. Replay runs it again and compares the SHA-256 hashes.` : `The first ${strategy} run is saved, and the scenario is locked from then on.`}
          </p>
          {(running || busy === "open") && <div className="mt-4"><LoadingBlock text={busy === "open" ? "Opening the scenario…" : `${busy === "replay" ? "Replaying" : "Simulating"} on the server… ${elapsed} s. Large scenarios take several seconds.`} /></div>}
          {view?.replay && !running && <ReplayResult replay={view.replay} hash={view.result_hash} />}
          {view?.saved === true && !running && <p className="mt-4 text-[13px] text-olive">Saved as a new result. Its hash is shown in the run details below.</p>}
        </Card>
      </div>

      <div className="mt-5">
        <CompareStrategies key={scenario?.id ?? "none"} scenario={scenario} payments={paymentOptions} refOf={refOf} onSaved={() => void refreshScenario()} />
      </div>

      {view ? (
        <>
          <BeforeAfter sim={view.simulation} />
          <div className="mt-5"><ImpactSummary sim={view.simulation} /></div>
          <div className="mt-5 grid grid-cols-1 items-start gap-5 xl:grid-cols-12">
            <div className="min-w-0 xl:col-span-7"><AffectedList key={view.result_id + view.result_hash} sim={view.simulation} /></div>
            <div className="min-w-0 xl:col-span-5"><ExposurePanel sim={view.simulation} refOf={refOf} /></div>
          </div>
          <div className="mt-5"><RunDetails view={view} scenarioName={scenario?.name ?? ""} /></div>
        </>
      ) : (
        <section className="mt-5">
          <Card title="Before and after" subtitle="Real figures from the simulator">
            <Empty text={scenario ? "Run the simulation to see the before and after figures. Nothing is shown until the simulator has produced it." : "Create a scenario, add disruptions and run it."} />
          </Card>
        </section>
      )}

      <div className="mt-5">
        <Card title="Recent scenarios" subtitle="Open one to see its saved result"
          aside={<button type="button" onClick={recent.reload} className="rounded-full border border-ink/15 bg-white px-3.5 py-1.5 text-xs font-semibold transition-colors hover:bg-sage/40">Refresh</button>}>
          {recent.state === "loading" && <LoadingBlock text="Loading scenarios…" />}
          {recent.state === "error" && recent.problem && <ProblemBanner problem={recent.problem} problemKey="recent" onRetry={recent.reload} />}
          {recent.state === "empty" && <Empty text="No scenario has been created yet." />}
          {recent.state === "ready" && recent.data && (
            <ul className="divide-y divide-ink/[0.07]">
              {recent.data.data.map((s) => (
                <li key={s.id} className="flex flex-wrap items-center justify-between gap-3 py-3">
                  <div className="min-w-0"><p className="truncate text-[14px] font-semibold">{s.name}</p>
                    <p className="text-[12px] text-ink/50">{new Date(s.created_at).toLocaleString("en-IN")} · seed {s.seed} · {s.disruptions.length} disruption{s.disruptions.length === 1 ? "" : "s"} · {s.results_count} result{s.results_count === 1 ? "" : "s"}</p></div>
                  <button type="button" disabled={busy !== null} onClick={() => void openScenario(s.id)} className="rounded-full bg-ink px-4 py-2 text-xs font-semibold text-white transition-colors hover:bg-olive disabled:opacity-40">Open</button>
                </li>
              ))}
            </ul>
          )}
        </Card>
      </div>
    </Page>
  );
}

function Line({ k, v }: { k: string; v: string }) {
  return <div className="flex items-baseline justify-between gap-4"><dt className="text-ink/55">{k}</dt><dd className="tnum text-right font-semibold">{v}</dd></div>;
}

function FormField({ label, error, children }: { label: string; error?: string; children: React.ReactNode }) {
  return (
    <label className="block text-[12px] font-semibold text-ink/60">{label}
      <div className="mt-1.5">{children}</div>
      {error && <span role="alert" className="mt-1 block text-[12px] font-medium text-clay">{error}</span>}
    </label>
  );
}

function ReplayResult({ replay, hash }: { replay: Replay; hash: string }) {
  return (
    <div role="status" className={`mt-4 rounded-2xl border px-4 py-3.5 text-[13px] leading-relaxed ${replay.matches ? "border-lime/40 bg-lime-soft/60 text-olive" : "border-[#e0a458]/60 bg-[#fbf1dd] text-[#6f4a10]"}`}>
      <p className="text-[14px] font-semibold">{replay.matches ? "Replay matches: the same hash was reproduced." : "Replay differs: the hash is not the same."}</p>
      <p className="mt-1">{replay.matches
        ? "The simulation ran again from the stored snapshot and gave byte-for-byte the same result. Nothing new was saved."
        : "The simulation ran again and gave a different result, which usually means the simulator changed. Both results are kept, and the mismatch is recorded."}</p>
      <dl className="mt-2.5 space-y-1 text-[11.5px]">
        <div><dt className="inline text-ink/55">Saved hash </dt><dd className="inline break-all font-mono">{replay.previous_result_hash}</dd></div>
        <div><dt className="inline text-ink/55">Replayed hash </dt><dd className="inline break-all font-mono">{hash}</dd></div>
      </dl>
    </div>
  );
}
