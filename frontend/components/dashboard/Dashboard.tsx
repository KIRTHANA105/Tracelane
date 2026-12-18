"use client";

import { useEffect, useMemo, useState } from "react";
import {
  getAllPages, getJSON, loadOne,
  type Bank, type Batch, type HealthResponse, type Loaded, type NetworkResponse, type Payment, type ReadyResponse,
} from "@/lib/api";
import { formatMinor } from "@/lib/format";
import { Card, Empty } from "./Card";
import { NetworkFlow } from "./NetworkFlow";
import { LiquidityBars } from "./LiquidityBars";
import { SettlementProgress } from "./SettlementProgress";
import { RecentPayments } from "./RecentPayments";

const OPEN = ["VALIDATED", "QUEUED", "HELD", "DELAYED"];

type Data = {
  live: boolean;
  ready: boolean;
  banks: Loaded<Bank[]>;
  payments: Loaded<Payment[]>;
  network: Loaded<NetworkResponse>;
  batches: Loaded<Batch[]>;
  at: Date;
};

export function Dashboard() {
  const [d, setD] = useState<Data | null>(null);

  useEffect(() => {
    let cancelled = false;
    (async () => {
      const [health, ready, banks, payments, network, batches] = await Promise.all([
        getJSON<HealthResponse>("/health"),
        getJSON<ReadyResponse>("/ready"),
        getAllPages<Bank>("/banks"),
        getAllPages<Payment>("/payments"),
        loadOne<NetworkResponse>("/analysis/network?status=SETTLED"),
        getAllPages<Batch>("/clearing/batches"),
      ]);
      if (cancelled) return;
      setD({
        live: health.kind === "response" && health.httpStatus === 200,
        ready: ready.kind === "response" && ready.httpStatus === 200,
        banks, payments, network, batches, at: new Date(),
      });
    })();
    return () => { cancelled = true; };
  }, []);

  const codes = useMemo(() => new Map(d?.banks.ok ? d.banks.data.map((b) => [b.id, b.bank_code]) : []), [d]);

  if (!d) return <Shell status={<Pill tone="wait" text="Checking system…" />}><p className="mt-10 text-sm text-ink/50">Loading live data from the backend…</p></Shell>;

  const status = !d.live ? <Pill tone="bad" text="Backend unreachable" />
    : !d.ready ? <Pill tone="warn" text="Backend up, database not ready" />
    : !d.network.ok ? <Pill tone="warn" text="Operational · analysis service unavailable" />
    : <Pill tone="ok" text="All systems operational" />;

  const pay = d.payments.ok ? d.payments.data : null;
  const counts: Record<string, number> = {};
  const sums = { open: 0, settled: 0 };
  for (const p of pay ?? []) {
    counts[p.status] = (counts[p.status] ?? 0) + 1;
    if (OPEN.includes(p.status)) sums.open += p.amount_minor;
    if (p.status === "SETTLED") sums.settled += p.amount_minor;
  }
  const open = OPEN.reduce((n, s) => n + (counts[s] ?? 0), 0);
  const more = d.payments.ok && d.payments.truncated ? "+" : "";
  const banks = d.banks.ok ? d.banks.data.filter((b) => !b.is_system) : null;
  const batchCounts: Record<string, number> | null = d.batches.ok
    ? d.batches.data.reduce<Record<string, number>>((m, b) => ({ ...m, [b.status]: (m[b.status] ?? 0) + 1 }), {})
    : null;

  const share = (n: number) => (pay && pay.length > 0 ? `${Math.round((n / pay.length) * 100)}% of payments` : "");
  const summary = pay ? `${open} payment${open === 1 ? " is" : "s are"} waiting to settle across ${banks?.length ?? 0} banks.` : "Live figures from the simulated backend.";

  return (
    <Shell status={status} at={d.at} summary={summary}>
      <div className="mt-8 grid grid-cols-2 gap-px overflow-hidden rounded-[26px] border border-ink/[0.08] bg-ink/[0.08] shadow-[var(--shadow-soft)] lg:grid-cols-4">
        <Kpi label="Banks" value={banks ? String(banks.length) : null} sub={banks ? `${banks.filter((b) => b.status !== "ACTIVE").length} paused or offline` : undefined} dot="#8c9f82" />
        <Kpi label="Payments" value={pay ? `${pay.length}${more}` : null} sub={pay ? `${counts.REJECTED ?? 0} rejected` : undefined} dot="#020907" />
        <Kpi label="Pending" value={pay ? `${open}${more}` : null} amount={pay ? formatMinor(sums.open) : undefined} sub={pay ? `in flight · ${share(open)}` : undefined} dot="#e0a458" />
        <Kpi label="Settled" value={pay ? `${counts.SETTLED ?? 0}${more}` : null} amount={pay ? formatMinor(sums.settled) : undefined} sub={pay ? `settled · ${share(counts.SETTLED ?? 0)}` : undefined} dot="#4ecb06" accent />
      </div>

      <div className="mt-5 grid grid-cols-1 items-start gap-5 lg:grid-cols-12">
        <div className="contents lg:col-span-8 lg:flex lg:flex-col lg:gap-5">
          <Card className="order-1 lg:order-none" title="Payment network" subtitle="Bank-to-bank payment flows, grouped into connected clusters">
            {d.network.ok ? <NetworkFlow net={d.network.data} /> : <Empty text={`Network analysis is unavailable: ${d.network.reason}`} />}
          </Card>
          <Card className="order-4 lg:order-none" title="Recent payments" subtitle="Newest first">
            {pay ? <RecentPayments payments={pay} codes={codes} /> : <Empty text={`Payments could not be loaded: ${d.payments.ok ? "" : d.payments.reason}`} />}
          </Card>
        </div>
        <div className="contents lg:col-span-4 lg:flex lg:flex-col lg:gap-5">
          <Card dark className="order-2 lg:order-none" title="Settlement progress" subtitle="All payments by status">
            {pay ? <SettlementProgress counts={counts} batches={batchCounts} /> : <Empty dark text={`Payments could not be loaded: ${d.payments.ok ? "" : d.payments.reason}`} />}
          </Card>
          <Card className="order-3 lg:order-none" title="Liquidity distribution" subtitle="Available liquidity vs open outgoing payments">
            {d.network.ok ? <LiquidityBars net={d.network.data} /> : <Empty text={`Liquidity data is unavailable: ${d.network.reason}`} />}
          </Card>
        </div>
      </div>
      <p className="mt-6 text-xs text-ink/40">All figures come from the live backend API. Amounts are in simulated INR.</p>
    </Shell>
  );
}

function Shell({ children, status, at, summary }: { children: React.ReactNode; status: React.ReactNode; at?: Date; summary?: string }) {
  return (
    <main className="mx-auto w-full max-w-[1240px] px-4 py-6 sm:px-8 sm:py-9 lg:px-10">
      <header className="flex flex-col gap-5 sm:flex-row sm:items-end sm:justify-between">
        <div className="min-w-0">
          <p className="text-[12px] font-semibold uppercase tracking-[0.16em] text-olive">Overview</p>
          <h1 className="mt-2 text-[34px] font-semibold leading-[1.05] tracking-[-0.03em] sm:text-[44px]">Welcome back</h1>
          <p className="mt-2.5 max-w-md text-[15px] leading-snug text-ink/55">{summary}</p>
        </div>
        <div className="flex flex-row items-center gap-3 sm:flex-col sm:items-end sm:gap-1.5">
          {status}
          {at && <span className="text-xs text-ink/40">Updated {at.toLocaleTimeString("en-IN")}</span>}
        </div>
      </header>
      {children}
    </main>
  );
}

function Pill({ tone, text }: { tone: "ok" | "warn" | "bad" | "wait"; text: string }) {
  const c = { ok: ["bg-lime-soft text-olive", "bg-lime"], warn: ["bg-[#f6e3c4] text-[#8a5a12]", "bg-[#e0a458]"], bad: ["bg-[#f1d4cb] text-clay", "bg-clay"], wait: ["bg-sage/50 text-ink/60", "bg-sage-deep"] }[tone];
  return <span className={`inline-flex items-center gap-2 rounded-full px-3.5 py-1.5 text-[13px] font-semibold ${c[0]}`}><i className={`h-2 w-2 rounded-full ${c[1]}`} />{text}</span>;
}

function Kpi({ label, value, sub, amount, dot, accent }: { label: string; value: string | null; sub?: string; amount?: string; dot: string; accent?: boolean }) {
  return (
    <div className={`min-w-0 px-5 py-5 transition-colors sm:px-6 sm:py-6 ${accent ? "bg-[#f6fbf0] hover:bg-[#eef8e3]" : "bg-card hover:bg-white"}`}>
      <p className="flex items-center gap-2 text-[11px] font-semibold uppercase tracking-[0.14em] text-ink/50">
        <i className="h-2 w-2 rounded-full" style={{ background: dot }} />{label}
      </p>
      <p className="tnum mt-3 text-[38px] font-semibold leading-none tracking-[-0.03em]">{value ?? "—"}</p>
      {amount && <p className="tnum mt-2.5 truncate text-[14px] font-semibold text-ink/80">{amount}</p>}
      <p className={`${amount ? "mt-0.5" : "mt-2.5"} text-[12px] leading-snug text-ink/50`}>{sub ?? (value === null ? "unavailable" : "")}</p>
      {accent && <span className="mt-3 block h-[3px] w-10 rounded-full bg-lime" aria-hidden />}
    </div>
  );
}
