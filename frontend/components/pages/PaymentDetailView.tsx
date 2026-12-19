"use client";

import { useCallback } from "react";
import Link from "next/link";
import { dataOf, useLive } from "@/lib/live";
import { formatMinor } from "@/lib/format";
import type { Attempt } from "@/lib/clearing";
import { explain, type HistoryEvent, type PaymentDetail } from "@/lib/payment";
import { useResource } from "@/lib/useResource";
import { Card } from "@/components/dashboard/Card";
import { Priority } from "@/components/dashboard/RecentPayments";
import { LoadingBlock, ProblemBanner } from "@/components/states";
import { Page, StatusPill } from "@/components/ui";
import { AttemptsTable, Timeline } from "@/components/payment/History";
import { PaymentActions } from "@/components/payment/PaymentActions";

const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;
const when = (iso: string) => new Date(iso).toLocaleString("en-IN", { day: "2-digit", month: "short", year: "numeric", hour: "2-digit", minute: "2-digit" });

export function PaymentDetailView({ id }: { id: string }) {
  const valid = UUID.test(id);
  const pay = useResource<PaymentDetail>(valid ? `/payments/${id}` : null);
  const hist = useResource<{ events: HistoryEvent[] }>(valid ? `/payments/${id}/history` : null);
  const att = useResource<{ data: Attempt[] }>(valid ? `/payments/${id}/attempts` : null);
  const live = useLive({ banks: true });
  const codes = new Map((dataOf(live.banks) ?? []).map((b) => [b.id, b.bank_code]));
  const reload = useCallback(() => { pay.reload(); hist.reload(); att.reload(); }, [pay, hist, att]);

  const back = <Link href="/payments" className="rounded-full border border-ink/15 bg-white px-4 py-2 text-[13px] font-semibold transition-colors hover:bg-sage/40">← All payments</Link>;
  const p = pay.data;

  if (!valid) {
    return <Page eyebrow="Payment" title="Not a payment id" right={back}><div className="mt-8"><ProblemBanner problem={{ title: "That is not a payment id", detail: "A payment id looks like 3f2b6c1e-8a4d-4b7e-9c11-0a1b2c3d4e5f. Open a payment from the Payments page.", tone: "warn", retryAfterSec: null, fields: [] }} problemKey="bad-id" /></div></Page>;
  }
  if (!p) {
    return (
      <Page eyebrow="Payment" title="Payment" right={back}>
        <div className="mt-8">{pay.problem ? <ProblemBanner problem={pay.problem} problemKey={`pay-${id}`} onRetry={pay.reload} /> : <LoadingBlock text="Loading the payment…" />}</div>
      </Page>
    );
  }

  const events = hist.data?.events ?? null;
  const attempts = att.data?.data ?? null;
  const code = (b: string) => codes.get(b) ?? b.slice(0, 8);
  const why = explain(p, events ?? [], attempts ?? []);

  const rows: [string, React.ReactNode][] = [
    ["Route", <b key="r">{code(p.payer_bank_id)} → {code(p.payee_bank_id)}</b>],
    ["Amount", <b key="a" className="tnum">{formatMinor(p.amount_minor)}</b>],
    ["Priority", <Priority key="p" level={p.priority} />],
    ["Deadline", p.deadline_at ? when(p.deadline_at) : "none"],
    ["Created", when(p.created_at)],
    ["Last change", when(p.updated_at)],
    ["Payment id", <span key="i" className="break-all font-mono text-[11.5px]">{p.id}</span>],
  ];

  return (
    <Page eyebrow="Payment" title={p.external_ref} right={back}
      summary={<span className="inline-flex flex-wrap items-center gap-2"><StatusPill status={p.status} reversed={p.reversed} /><span className="tnum">{formatMinor(p.amount_minor)}</span><span>· {code(p.payer_bank_id)} → {code(p.payee_bank_id)}</span></span>}>
      <div className="mt-8 grid grid-cols-[minmax(0,1fr)] gap-5 lg:grid-cols-12">
        <div className="grid min-w-0 grid-cols-[minmax(0,1fr)] gap-5 lg:col-span-7">
          <Card title="What this means" subtitle={why.headline}
            aside={<button type="button" onClick={reload} className="rounded-full border border-ink/15 bg-white px-3.5 py-1.5 text-xs font-semibold transition-colors hover:bg-sage/40">Refresh</button>}>
            <div className="space-y-2.5 text-[13.5px] leading-relaxed text-ink/75">{why.lines.map((l, i) => <p key={i}>{l}</p>)}</div>
            {p.status_reason && <p className="mt-4 rounded-xl bg-white px-3.5 py-2.5 text-[12px] text-ink/60"><span className="font-semibold text-ink/45">Status reason from the server:</span> {p.status_reason}</p>}
          </Card>
          <Card title="Actions" subtitle="Hold, release or cancel. Each needs a reason and is recorded in the history.">
            <PaymentActions payment={p} onChanged={reload} />
          </Card>
          <Card title="Settlement attempts" subtitle="Every try by a batch run, in order.">
            {att.problem && !attempts ? <ProblemBanner problem={att.problem} problemKey="att" onRetry={att.reload} /> : attempts ? <AttemptsTable attempts={attempts} /> : <LoadingBlock text="Loading attempts…" />}
          </Card>
        </div>
        <div className="grid min-w-0 grid-cols-[minmax(0,1fr)] content-start gap-5 lg:col-span-5">
          <Card title="Details">
            <dl className="grid grid-cols-[auto_minmax(0,1fr)] gap-x-5 gap-y-3 text-[13px]">
              {rows.map(([k, v]) => <div key={k} className="contents"><dt className="text-ink/45">{k}</dt><dd className="min-w-0">{v}</dd></div>)}
            </dl>
          </Card>
          <Card title="History" subtitle="Every status change, oldest first.">
            {hist.problem && !events ? <ProblemBanner problem={hist.problem} problemKey="hist" onRetry={hist.reload} /> : events ? <Timeline events={events} /> : <LoadingBlock text="Loading history…" />}
          </Card>
        </div>
      </div>
    </Page>
  );
}
