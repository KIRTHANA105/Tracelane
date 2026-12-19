"use client";

import { useCallback, useState } from "react";
import Link from "next/link";
import { dataOf, useLive } from "@/lib/live";
import { pickBatch, type Batch, type BatchDetail } from "@/lib/clearing";
import { usePaged } from "@/lib/usePaged";
import { useResource } from "@/lib/useResource";
import { Card } from "@/components/dashboard/Card";
import { LiveBadge, Notice, Page } from "@/components/ui";
import { LoadingBlock, ProblemBanner } from "@/components/states";
import { CreateBatch } from "@/components/clearing/CreateBatch";
import { BatchActions, BatchList, BatchPill, ClearingFigures, MembersTable, batchListPath, type BatchFilter } from "@/components/clearing/BatchParts";

export function ClearingView() {
  const live = useLive({ banks: true });
  const banks = dataOf(live.banks);
  const codeOf = useCallback((id: string) => banks?.find((b) => b.id === id)?.bank_code ?? id.slice(0, 8), [banks]);

  const [filter, setFilter] = useState<BatchFilter>("ALL");
  const batches = usePaged<Batch>(batchListPath(filter), 25);
  const [chosen, setChosen] = useState<string | null>(null);
  const selected = chosen ?? pickBatch(batches.items)?.id ?? null;
  const detail = useResource<BatchDetail>(selected ? `/clearing/batches/${selected}` : null);
  const d = detail.data && detail.data.id === selected ? detail.data : null;

  const [version, setVersion] = useState(0); // bumps when a batch changes, so the eligible list is re-read
  const changed = () => { batches.reload(); detail.reload(); setVersion((v) => v + 1); };

  return (
    <Page eyebrow="Clearing" title="Clearing batches"
      summary="Group queued payments into a batch and calculate what netting would save. Calculated figures are shown, not settled."
      right={<LiveBadge live={live} />}>
      <div className="mt-8 grid grid-cols-[minmax(0,1fr)] gap-6">
        <Notice tone="info">All data is <b>simulated</b>. Net figures show how much liquidity netting <i>could</i> save; settlement still moves each payment on its own, in order. Run a calculated batch on the <Link href="/settlement" className="font-semibold text-olive underline underline-offset-2">Settlement</Link> page.</Notice>

        <CreateBatch bankCode={codeOf} refreshToken={version} onCreated={(b) => { setFilter("ALL"); setChosen(b.id); batches.reload(); }} />

        <div className="grid gap-6 xl:grid-cols-[minmax(0,4fr)_minmax(0,8fr)]">
          <BatchList paged={batches} filter={filter} onFilter={(f) => { setFilter(f); setChosen(null); }} selectedId={selected} onSelect={(b) => setChosen(b.id)} subtitle="Newest first. Pick one to see its figures." />

          <Card title={d ? d.batch_ref : "Batch details"} subtitle={d ? `${d.strategy} · ${d.payment_count} payment${d.payment_count === 1 ? "" : "s"}` : undefined}
            aside={d ? <BatchPill status={d.status} /> : undefined}>
            {selected === null ? <p className="text-sm text-ink/50">Create or pick a batch to see its details.</p>
              : !d && detail.problem ? <ProblemBanner problem={detail.problem} problemKey={`detail-${selected}`} onRetry={detail.reload} />
              : !d ? <LoadingBlock text="Loading the batch…" />
              : <Detail d={d} onChanged={changed} />}
          </Card>
        </div>
      </div>
    </Page>
  );
}

function Detail({ d, onChanged }: { d: BatchDetail; onChanged: () => void }) {
  return (
    <div className="grid grid-cols-[minmax(0,1fr)] gap-7">
      <div>
        <BatchActions batch={d} allowRun={false} onChanged={onChanged} />
        {d.status === "CALCULATED" && <p className="mt-3 text-[12.5px] text-ink/55">Calculated and ready. <Link href="/settlement" className="font-semibold text-olive underline underline-offset-2">Run it on the Settlement page</Link>.</p>}
        {d.status === "CANCELLED" && d.cancel_reason && <p className="mt-3 text-[12.5px] text-ink/60">Cancelled: {d.cancel_reason}</p>}
        {d.status === "FAILED" && d.failure_reason && <p className="mt-3 text-[12.5px] text-clay">Failed: {d.failure_reason}</p>}
      </div>

      {d.clearing ? (
        <section>
          <h3 className="mb-3 text-[15px] font-semibold">Clearing figures</h3>
          <ClearingFigures clearing={d.clearing} />
        </section>
      ) : (
        <p className="rounded-2xl border border-dashed border-ink/15 px-5 py-5 text-center text-sm text-ink/50">
          {d.status === "CREATED" ? "Not calculated yet. Calculate the clearing to see gross, bilateral and multilateral net figures." : "This batch has no clearing figures."}
        </p>
      )}

      <section>
        <h3 className="mb-3 text-[15px] font-semibold">Payments in this batch</h3>
        <MembersTable detail={d} />
      </section>
    </div>
  );
}
