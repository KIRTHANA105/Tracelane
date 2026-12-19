"use client";

import { useCallback, useState } from "react";
import Link from "next/link";
import { dataOf, useLive } from "@/lib/live";
import { pickBatch, type Batch, type BatchDetail, type Results } from "@/lib/clearing";
import { usePaged } from "@/lib/usePaged";
import { useResource } from "@/lib/useResource";
import { useBatchRun } from "@/lib/useBatchRun";
import { Card } from "@/components/dashboard/Card";
import { LiveBadge, Notice, Page } from "@/components/ui";
import { LoadingBlock, ProblemBanner } from "@/components/states";
import { BatchActions, BatchList, BatchPill, batchListPath, type BatchFilter } from "@/components/clearing/BatchParts";
import { RunProgress, RunResults } from "@/components/clearing/RunPanels";
import { LedgerCard, QueueCard } from "@/components/clearing/QueueLedger";

export function SettlementView() {
  const live = useLive({ banks: true, accounts: true, payments: true });
  const banks = dataOf(live.banks), accounts = dataOf(live.accounts), payments = dataOf(live.payments);
  const bankCode = useCallback((id: string) => banks?.find((b) => b.id === id)?.bank_code ?? id.slice(0, 8), [banks]);
  const accountLabel = useCallback((id: string) => {
    const a = accounts?.find((x) => x.id === id);
    return a ? `${bankCode(a.bank_id)} · ${a.kind.toLowerCase()}` : id.slice(0, 8);
  }, [accounts, bankCode]);
  const paymentRef = useCallback((id: string) => payments?.find((p) => p.id === id)?.external_ref ?? id.slice(0, 8), [payments]);

  const [filter, setFilter] = useState<BatchFilter>("ALL");
  const batches = usePaged<Batch>(batchListPath(filter), 25);
  const [chosen, setChosen] = useState<string | null>(null);
  const selected = chosen ?? pickBatch(batches.items)?.id ?? null;
  const detail = useResource<BatchDetail>(selected ? `/clearing/batches/${selected}` : null);
  const d = detail.data && detail.data.id === selected ? detail.data : null;
  const batchRef = useCallback((id: string) => batches.items.find((b) => b.id === id)?.batch_ref ?? id.slice(0, 8), [batches.items]);

  // Poll while the batch is RUNNING (also when the page is opened on a batch that is already running).
  const running = d?.status === "RUNNING" ? d.id : null;
  const [version, setVersion] = useState(0); // bumps when a batch changes or a run ends, so the queue and ledger are re-read
  const finished = useCallback(() => { batches.reload(); detail.reload(); setVersion((n) => n + 1); }, [batches, detail]);
  const run = useBatchRun(running, finished);

  const finalStatus = d && (d.status === "COMPLETED" || d.status === "FAILED") ? d.id : null;
  const results = useResource<Results>(finalStatus ? `/settlement/batches/${finalStatus}/results` : null);
  const res = results.data && finalStatus && results.data.batch.id === finalStatus ? results.data : null;

  const changed = () => { batches.reload(); detail.reload(); setVersion((n) => n + 1); };

  return (
    <Page eyebrow="Settlement" title="Settle a batch"
      summary="Run a calculated batch. Payments settle one by one against real balances, with the ledger written in the same transaction."
      right={<LiveBadge live={live} />}>
      <div className="mt-8 grid grid-cols-[minmax(0,1fr)] gap-6">
        <Notice tone="info">All data is <b>simulated</b>. A run is asynchronous: the server accepts it and works through the batch in passes; this page follows it until it finishes. Need a batch? <Link href="/clearing" className="font-semibold text-olive underline underline-offset-2">Create and calculate one on the Clearing page</Link>.</Notice>

        <div className="grid gap-6 xl:grid-cols-[minmax(0,4fr)_minmax(0,8fr)]">
          <BatchList paged={batches} filter={filter} onFilter={(f) => { setFilter(f); setChosen(null); }} selectedId={selected} onSelect={(b) => setChosen(b.id)} title="Batches" subtitle="A running or calculated batch is picked first." />

          <Card title={d ? d.batch_ref : "Selected batch"} subtitle={d ? `${d.strategy} · ${d.payment_count} payment${d.payment_count === 1 ? "" : "s"}` : undefined}
            aside={d ? <BatchPill status={d.status} /> : undefined}>
            {selected === null ? <p className="text-sm text-ink/50">There is no batch yet. Create one on the Clearing page.</p>
              : !d && detail.problem ? <ProblemBanner problem={detail.problem} problemKey={`detail-${selected}`} onRetry={detail.reload} />
              : !d ? <LoadingBlock text="Loading the batch…" />
              : (
                <div className="grid grid-cols-[minmax(0,1fr)] gap-6">
                  <BatchActions batch={d} allowRun onChanged={changed} />
                  {d.status === "CREATED" && <p className="text-[13px] text-ink/60">This batch is not calculated yet. <Link href="/clearing" className="font-semibold text-olive underline underline-offset-2">Calculate it on the Clearing page</Link> to make it runnable.</p>}
                  {d.status === "CANCELLED" && <p className="text-[13px] text-ink/60">Cancelled{d.cancel_reason ? `: ${d.cancel_reason}` : "."} Nothing was settled.</p>}
                  {d.status === "FAILED" && <div className="rounded-2xl border border-clay/40 bg-[#f6e0d8] px-4 py-3.5 text-[13px] text-[#7d3520]"><p className="font-semibold">The run failed</p><p className="mt-1">{d.failure_reason ?? "The server gave no reason."} Payments settled before the failure stay settled.</p></div>}
                  {d.status === "RUNNING" && <RunProgress run={run} batch={d} onChanged={changed} />}
                </div>
              )}
          </Card>
        </div>

        {finalStatus && (
          <Card title="Results" subtitle="What the run did, payment by payment.">
            {res ? <RunResults results={res}  />
              : results.problem ? <ProblemBanner problem={results.problem} problemKey={`res-${finalStatus}`} onRetry={results.reload} />
              : <LoadingBlock text="Loading the results…" />}
          </Card>
        )}

        <QueueCard bankCode={bankCode} batchRef={batchRef} refreshToken={version} />
        <LedgerCard accountLabel={accountLabel} paymentRef={paymentRef} refreshToken={version} />
      </div>
    </Page>
  );
}
