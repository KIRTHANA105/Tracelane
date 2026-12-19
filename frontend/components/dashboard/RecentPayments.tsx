import type { Payment } from "@/lib/api";
import { formatMinor } from "@/lib/format";
import { Empty } from "./Card";

export const PILL: Record<string, { cls: string; dot: string }> = {
  SETTLED: { cls: "bg-lime-soft text-olive", dot: "bg-lime" },
  QUEUED: { cls: "bg-sage/60 text-ink/70", dot: "bg-sage-deep" },
  VALIDATED: { cls: "bg-sage/60 text-ink/70", dot: "bg-sage-deep" },
  HELD: { cls: "bg-sage/60 text-ink/70", dot: "bg-sage-deep" },
  DELAYED: { cls: "bg-[#f6e3c4] text-[#8a5a12]", dot: "bg-[#e0a458]" },
  REJECTED: { cls: "bg-[#f1d4cb] text-clay", dot: "bg-clay" },
  FAILED: { cls: "bg-[#f1d4cb] text-clay", dot: "bg-clay" },
};

export function Priority({ level }: { level: number }) {
  return (
    <span className="inline-flex items-end gap-[2px]" title={`Priority ${level} of 5 (5 = most urgent)`} aria-label={`Priority ${level} of 5`}>
      {[1, 2, 3, 4, 5].map((i) => (
        <i key={i} className={`w-[3px] rounded-sm ${i <= level ? (level >= 4 ? "bg-clay" : "bg-olive") : "bg-ink/12"}`} style={{ height: 4 + i * 2 }} />
      ))}
    </span>
  );
}

export function RecentPayments({ payments, codes }: { payments: Payment[]; codes: Map<string, string> }) {
  const rows = payments.slice(0, 8);
  if (rows.length === 0) return <Empty text="No payments yet." />;
  return (
    <div className="-mx-2 sm:-mx-3">
      <table className="w-full table-fixed text-sm">
        <thead>
          <tr className="text-left text-[10.5px] font-semibold uppercase tracking-[0.12em] text-ink/40">
            <th className="w-[36%] px-2 pb-3 sm:w-[30%] sm:px-3">Payment</th>
            <th className="px-2 pb-3 sm:px-3">Route</th>
            <th className="hidden px-3 pb-3 md:table-cell md:w-[11%]">Priority</th>
            <th className="w-[28%] px-2 pb-3 text-right sm:w-[19%] sm:px-3">Amount</th>
            <th className="hidden w-[18%] px-3 pb-3 sm:table-cell">Status</th>
          </tr>
        </thead>
        <tbody>
          {rows.map((p) => {
            const st = PILL[p.status] ?? PILL.QUEUED;
            const d = new Date(p.created_at);
            return (
              <tr key={p.id} className="group border-t border-ink/[0.07] transition-colors hover:bg-sage/30">
                <td className="px-2 py-3.5 sm:px-3">
                  <span className="block truncate font-mono text-[12.5px] font-semibold" title={p.external_ref}>{p.external_ref}</span>
                  <span className="mt-0.5 block truncate text-[10.5px] text-ink/40" title={p.id}><span className="font-mono">#{p.id.slice(0, 8)}</span> · {d.toLocaleDateString("en-IN", { day: "2-digit", month: "short" })}, {d.toLocaleTimeString("en-IN", { hour: "2-digit", minute: "2-digit" })}</span>
                </td>
                <td className="px-2 py-3.5 sm:px-3">
                  <span className="flex flex-wrap items-center gap-x-1.5 text-[12.5px] font-semibold">
                    <span>{codes.get(p.payer_bank_id) ?? "?"}</span>
                    <svg width="14" height="10" viewBox="0 0 14 10" className="shrink-0 text-ink/30" aria-label="to"><path d="M1 5h11M8 1l4 4-4 4" fill="none" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" strokeLinejoin="round" /></svg>
                    <span>{codes.get(p.payee_bank_id) ?? "?"}</span>
                  </span>
                  <span className={`mt-1.5 inline-flex items-center gap-1.5 rounded-full px-2 py-0.5 text-[10.5px] font-semibold sm:hidden ${st.cls}`}>
                    <i className={`h-1.5 w-1.5 rounded-full ${st.dot}`} />{p.status.toLowerCase()}
                  </span>
                </td>
                <td className="hidden px-3 py-3.5 md:table-cell"><Priority level={p.priority} /></td>
                <td className="tnum px-2 py-3.5 text-right text-[13px] font-semibold sm:px-3">{formatMinor(p.amount_minor)}</td>
                <td className="hidden px-3 py-3.5 sm:table-cell">
                  <span className={`inline-flex items-center gap-1.5 rounded-full px-2.5 py-1 text-[11px] font-semibold ${st.cls}`}>
                    <i className={`h-1.5 w-1.5 rounded-full ${st.dot}`} />{p.status.toLowerCase()}{p.reversed ? " · reversed" : ""}
                  </span>
                </td>
              </tr>
            );
          })}
        </tbody>
      </table>
    </div>
  );
}
