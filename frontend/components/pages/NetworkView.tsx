"use client";

import { useMemo } from "react";
import { dataOf, useLive } from "@/lib/live";
import { formatMinor, formatMinorShort } from "@/lib/format";
import { Card, Empty } from "@/components/dashboard/Card";
import { NetworkFlow } from "@/components/dashboard/NetworkFlow";
import { LiveBadge, Page } from "@/components/ui";

export function NetworkView() {
  const live = useLive({ network: true });
  const net = dataOf(live.network);

  const pressure = useMemo(
    () => (net?.nodes ?? []).filter((n) => n.insufficient_liquidity)
      .map((n) => ({ n, gap: n.open_outgoing_minor - n.available_balance_minor }))
      .sort((a, b) => b.gap - a.gap).slice(0, 8),
    [net],
  );
  const isolated = net ? net.nodes.length - new Set(net.edges.flatMap((e) => [e.payer_bank_id, e.payee_bank_id])).size : 0;

  return (
    <Page eyebrow="Payment network" title="Payment network" right={<LiveBadge live={live} />}
      summary="Who pays whom, and where a liquidity shortage could hold payments up. Potential exposure only, not a proven dependency.">
      {live.network && !live.network.ok ? (
        <div className="mt-8"><Empty text={`Network analysis is unavailable: ${live.network.reason}. The analysis service may be starting; try again shortly.`} /></div>
      ) : (
        <>
          {net && (
            <dl className="mt-8 flex flex-wrap gap-x-10 gap-y-4 border-y border-ink/10 py-5">
              {[
                ["Banks in graph", String(net.snapshot.bank_count)],
                ["Payment flows", String(net.edges.length)],
                ["Connected clusters", String(net.components.length)],
                ["Isolated banks", String(isolated)],
                ["Short of liquidity", String(net.totals.insufficient_liquidity_bank_count)],
              ].map(([k, v], i) => (
                <div key={k}>
                  <dt className="text-[11px] font-semibold uppercase tracking-[0.14em] text-ink/45">{k}</dt>
                  <dd className={`tnum mt-1 text-[30px] font-semibold leading-none tracking-[-0.03em] ${i === 4 ? "text-clay" : ""}`}>{v}</dd>
                </div>
              ))}
            </dl>
          )}
          <div className="mt-5 grid grid-cols-1 items-start gap-5 lg:grid-cols-12">
            <Card className="lg:col-span-9" title="Flow map" subtitle="Connected clusters of banks, largest first. Hover a bank or a flow for details.">
              {net ? <NetworkFlow net={net} max={12} wide /> : <Empty text="Loading the network…" />}
            </Card>
            <div className="flex flex-col gap-5 lg:col-span-3">
              <Card dark title="Under pressure" subtitle="Largest shortfalls">
                {pressure.length === 0 ? <Empty dark text="No bank is short of liquidity." /> : (
                  <ul className="-mx-2 space-y-0.5">
                    {pressure.map(({ n, gap }) => (
                      <li key={n.bank_id} className="rounded-lg px-2 py-2 transition-colors hover:bg-white/[0.06]">
                        <div className="flex items-center justify-between gap-2 text-[13px]"><b className="font-semibold">{n.bank_code}</b><span className="tnum font-semibold text-[#e98a6c]" title={formatMinor(gap)}>−{formatMinorShort(gap)}</span></div>
                        <p className="text-[11px] text-white/45">{formatMinorShort(n.available_balance_minor)} available · {formatMinorShort(n.open_outgoing_minor)} due out</p>
                      </li>
                    ))}
                  </ul>
                )}
                {net && net.totals.insufficient_liquidity_bank_count > pressure.length && <p className="mt-3 text-[11.5px] text-white/40">Top {pressure.length} of {net.totals.insufficient_liquidity_bank_count} shown.</p>}
              </Card>
              <Card title="How to read it">
                <ul className="space-y-2.5 text-[12.5px] leading-snug text-ink/65">
                  <li><b className="text-ink">Arrow</b> points from payer to payee.</li>
                  <li><b className="text-ink">Dashed olive</b> flows still have open payments; <b className="text-ink">solid green</b> are settled.</li>
                  <li><b className="text-clay">Red dashed ring</b> marks a bank that cannot cover its open outgoing payments.</li>
                </ul>
              </Card>
            </div>
          </div>
        </>
      )}
    </Page>
  );
}
