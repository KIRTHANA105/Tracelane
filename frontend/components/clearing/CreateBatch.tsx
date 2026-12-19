"use client";

import { useMemo, useState } from "react";
import { formatMinor } from "@/lib/format";
import { describeFailure, request, type Readable } from "@/lib/http";
import { MAX_BATCH_PAYMENTS, type Batch, type BatchDetail, type QueueItem } from "@/lib/clearing";
import { usePaged } from "@/lib/usePaged";
import { Card, Empty } from "@/components/dashboard/Card";
import { Chip, SearchBox } from "@/components/ui";
import { LoadingBlock, ProblemBanner } from "@/components/states";
import { field } from "@/components/scenario/DisruptionForm";

/**
 * Create a batch: a strategy, then either every eligible payment (nothing ticked) or a chosen set. The eligible
 * payments are the QUEUED and DELAYED ones that are not already in an open batch, from GET /settlement/queue.
 */
export function CreateBatch({ bankCode, onCreated, refreshToken }: { bankCode: (id: string) => string; onCreated: (b: Batch) => void; refreshToken: number }) {
  const queue = usePaged<QueueItem>("/settlement/queue", 100, refreshToken);
  const [strategy, setStrategy] = useState<"FIFO" | "PRIORITY">("FIFO");
  const [picked, setPicked] = useState<Set<string>>(new Set());
  const [search, setSearch] = useState("");
  const [shown, setShown] = useState(12);
  const [ref, setRef] = useState("");
  const [busy, setBusy] = useState(false);
  const [problem, setProblem] = useState<{ readable: Readable; key: number } | null>(null);
  const [fieldError, setFieldError] = useState("");

  const eligible = useMemo(() => queue.items.filter((p) => p.open_batch_id === null), [queue.items]);
  const inOpen = queue.items.length - eligible.length;
  const q = search.trim().toLowerCase();
  const visible = useMemo(() => (q === "" ? eligible : eligible.filter((p) => `${p.external_ref} ${bankCode(p.payer_bank_id)} ${bankCode(p.payee_bank_id)}`.toLowerCase().includes(q))), [eligible, q, bankCode]);
  const pickedNow = useMemo(() => new Set([...picked].filter((id) => eligible.some((p) => p.id === id))), [picked, eligible]); // ignore ones that left the queue
  const willInclude = pickedNow.size > 0 ? pickedNow.size : eligible.length;
  const tooMany = willInclude > MAX_BATCH_PAYMENTS;

  const toggle = (id: string) => setPicked((old) => { const n = new Set(old); if (n.has(id)) n.delete(id); else n.add(id); return n; });

  const create = async () => {
    setFieldError(""); setProblem(null);
    const batchRef = ref.trim();
    if (batchRef.length > 64) { setFieldError("The batch reference can be at most 64 characters."); return; }
    if (willInclude === 0) { setFieldError("There is no eligible payment to put into a batch."); return; }
    if (tooMany) { setFieldError(`A batch holds at most ${MAX_BATCH_PAYMENTS} payments. Tick the ones to include.`); return; }
    setBusy(true);
    const body: Record<string, unknown> = { strategy };
    if (pickedNow.size > 0) body.payment_ids = [...pickedNow];
    if (batchRef) body.batch_ref = batchRef;
    const res = await request<BatchDetail>("POST", "/clearing/batches", body);
    setBusy(false);
    if (!res.ok) { setProblem({ readable: describeFailure(res.failure), key: Date.now() }); queue.reload(); return; }    setPicked(new Set()); setRef("");
    queue.reload();
    onCreated(res.body);
  };

  return (
    <Card title="Create a batch" subtitle="Group queued payments so they can be cleared and settled together."
      aside={<button type="button" onClick={queue.reload} className="rounded-full border border-ink/15 bg-white px-3.5 py-1.5 text-xs font-semibold transition-colors hover:bg-sage/40">Refresh</button>}>
      <div className="grid gap-6 lg:grid-cols-[minmax(0,1fr)_minmax(0,1.4fr)]">
        <div>
          <p className="text-[11px] font-semibold uppercase tracking-[0.14em] text-ink/45">Settlement order</p>
          <div className="mt-2.5 flex flex-wrap gap-2" role="group" aria-label="Strategy">
            <Chip active={strategy === "FIFO"} onClick={() => setStrategy("FIFO")}>FIFO</Chip>
            <Chip active={strategy === "PRIORITY"} onClick={() => setStrategy("PRIORITY")}>Priority</Chip>
          </div>
          <p className="mt-3 text-[12.5px] leading-relaxed text-ink/55">
            {strategy === "FIFO" ? "Payments are attempted oldest first." : "Payments are attempted by priority (a higher number goes first), then by earliest deadline, then oldest."}
            {" "}Dependency-aware and optimized ordering arrive in a later phase.
          </p>
          <label className="mt-5 block text-[12px] font-semibold text-ink/60">Batch reference <span className="font-normal text-ink/40">(optional)</span>
            <input className={`${field} mt-1.5`} value={ref} maxLength={64} onChange={(e) => { setRef(e.target.value); setFieldError(""); }} placeholder="generated if left empty" />
          </label>
          <div className="mt-5 rounded-2xl bg-sage/35 px-4 py-3 text-[13px] leading-snug">
            {queue.loading ? "Counting eligible payments…" : willInclude === 0 ? "No eligible payment." : (
              <><b>{willInclude}</b> payment{willInclude === 1 ? "" : "s"} will be included{pickedNow.size === 0 ? " (all eligible)" : " (your selection)"}.</>
            )}
          </div>
          {fieldError && <p role="alert" className="mt-2 text-[12.5px] font-medium text-clay">{fieldError}</p>}
          <button type="button" onClick={() => void create()} disabled={busy || queue.loading}
            className="mt-4 w-full rounded-full bg-lime px-5 py-3 text-[14px] font-bold text-ink shadow-[0_10px_22px_-12px_rgba(78,203,6,0.9)] transition-all hover:brightness-95 disabled:opacity-50">
            {busy ? "Creating…" : "Create batch"}
          </button>
          {problem && <div className="mt-4"><ProblemBanner problem={problem.readable} problemKey={problem.key} onRetry={() => void create()} /></div>}
        </div>

        <div className="min-w-0">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <p className="text-[11px] font-semibold uppercase tracking-[0.14em] text-ink/45">Eligible payments · {eligible.length}{queue.hasMore ? "+" : ""}</p>
            {pickedNow.size > 0 && <button type="button" onClick={() => setPicked(new Set())} className="text-xs font-semibold text-olive underline-offset-2 hover:underline">Clear selection ({pickedNow.size})</button>}
          </div>
          <div className="mt-2.5"><SearchBox value={search} onChange={(v) => { setSearch(v); setShown(12); }} placeholder="Search by reference or bank" /></div>
          <div className="mt-3">
            {queue.loading ? <LoadingBlock text="Loading the settlement queue…" />
              : queue.problem && queue.items.length === 0 ? <ProblemBanner problem={queue.problem} problemKey="queue" onRetry={queue.reload} />
              : eligible.length === 0 ? <Empty text={inOpen > 0 ? `All ${inOpen} queued payment${inOpen === 1 ? " is" : "s are"} already in an open batch.` : "No payment is queued. Payments appear here once they are QUEUED or DELAYED."} />
              : visible.length === 0 ? <Empty text="No eligible payment matches the search." />
              : (
                <ul className="max-h-88 divide-y divide-ink/[0.07] overflow-y-auto rounded-2xl border border-ink/10 bg-white">
                  {visible.slice(0, shown).map((p) => (
                    <li key={p.id}>
                      <label className="flex cursor-pointer items-center gap-3 px-3.5 py-2.5 transition-colors hover:bg-sage/30">
                        <input type="checkbox" checked={pickedNow.has(p.id)} onChange={() => toggle(p.id)} className="h-4 w-4 shrink-0 accent-lime" />
                        <span className="min-w-0 flex-1">
                          <span className="block truncate font-mono text-[12.5px] font-semibold">{p.external_ref}</span>
                          <span className="block text-[11.5px] text-ink/50">{bankCode(p.payer_bank_id)} → {bankCode(p.payee_bank_id)} · priority {p.priority} · {p.status.toLowerCase()}</span>
                        </span>
                        <span className="tnum shrink-0 text-[13px] font-semibold">{formatMinor(p.amount_minor)}</span>
                      </label>
                    </li>
                  ))}
                </ul>
              )}
            {visible.length > shown && <button type="button" onClick={() => setShown(shown + 12)} className="mt-3 rounded-full bg-ink px-4 py-2 text-xs font-semibold text-white transition-colors hover:bg-olive">Show {Math.min(12, visible.length - shown)} more</button>}
            {queue.hasMore && <button type="button" onClick={queue.loadMore} disabled={queue.loadingMore} className="ml-2 mt-3 rounded-full border border-ink/15 bg-white px-4 py-2 text-xs font-semibold transition-colors hover:bg-sage/40 disabled:opacity-40">{queue.loadingMore ? "Loading…" : "Load more from the queue"}</button>}
            {inOpen > 0 && eligible.length > 0 && <p className="mt-3 text-xs text-ink/45">{inOpen} queued payment{inOpen === 1 ? " is" : "s are"} already in an open batch and cannot join another.</p>}
          </div>
        </div>
      </div>
    </Card>
  );
}
