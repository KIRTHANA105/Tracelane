"use client";

import type { Attempt } from "@/lib/clearing";
import { describeEvent, reasonParts, type HistoryEvent } from "@/lib/payment";
import { Empty } from "@/components/dashboard/Card";
import { th } from "@/components/ui";

const when = (iso: string) => new Date(iso).toLocaleString("en-IN", { day: "2-digit", month: "short", hour: "2-digit", minute: "2-digit", second: "2-digit" });

const DOT: Record<string, string> = { SETTLED: "bg-lime", REJECTED: "bg-clay", FAILED: "bg-clay", HELD: "bg-[#e0a458]", DELAYED: "bg-[#e0a458]" };

/** Every status change of the payment, oldest first, with who or what caused it. */
export function Timeline({ events }: { events: HistoryEvent[] }) {
  if (events.length === 0) return <Empty text="No history yet." />;
  return (
    <ol className="relative ml-2 border-l border-ink/15">
      {events.map((e) => {
        const d = describeEvent(e);
        return (
          <li key={e.seq} className="relative pb-5 pl-6 last:pb-0">
            <i className={`absolute -left-[5px] top-1.5 h-2.5 w-2.5 rounded-full ring-4 ring-card ${DOT[e.to_status] ?? "bg-sage-deep"}`} aria-hidden />
            <p className="text-[13.5px] font-semibold leading-snug">{d.title}</p>
            {d.detail && <p className="mt-0.5 text-[12.5px] leading-snug text-ink/60">{d.detail}</p>}
            <p className="mt-1 text-[11.5px] text-ink/40">
              {when(e.at)} · {e.from_status ? `${e.from_status.toLowerCase()} → ` : ""}{e.to_status.toLowerCase()} · {e.actor}
            </p>
          </li>
        );
      })}
    </ol>
  );
}

/** Every settlement attempt, in execution order. The reason is the server's own text. */
export function AttemptsTable({ attempts }: { attempts: Attempt[] }) {
  if (attempts.length === 0) return <Empty text="No settlement attempt has been made for this payment." />;
  return (
    <div className="-mx-2 overflow-x-auto sm:-mx-3">
      <table className="w-full min-w-[34rem] text-sm">
        <thead><tr><th className={`${th} text-right`}>#</th><th className={th}>Batch</th><th className={`${th} text-right`}>Pass</th><th className={`${th} text-right`}>Try</th><th className={th}>Result</th><th className={th}>Reason</th><th className={th}>When</th></tr></thead>
        <tbody>
          {attempts.map((a) => (
            <tr key={a.id} className="border-t border-ink/[0.07] align-top">
              <td className="tnum px-3 py-2.5 text-right text-ink/45">{a.seq}</td>
              <td className="px-3 py-2.5 font-mono text-[12px]">{a.batch_id.slice(0, 8)}</td>
              <td className="tnum px-3 py-2.5 text-right">{a.pass_no}</td>
              <td className="tnum px-3 py-2.5 text-right">{a.attempt_no}</td>
              <td className="px-3 py-2.5 text-[12.5px] font-semibold">{a.result === "QUEUED" ? "not settled" : a.result.toLowerCase()}</td>
              <td className="max-w-[20rem] px-3 py-2.5 text-[12px] leading-snug text-ink/65">{a.reason ? <>{reasonParts(a.reason).code ? <b className="font-semibold">{reasonParts(a.reason).code}</b> : null}{reasonParts(a.reason).code ? ": " : ""}{reasonParts(a.reason).text}</> : ""}</td>
              <td className="whitespace-nowrap px-3 py-2.5 text-[11.5px] text-ink/45">{when(a.created_at)}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

