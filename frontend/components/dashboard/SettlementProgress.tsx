import { Empty } from "./Card";

const ORDER = ["SETTLED", "QUEUED", "DELAYED", "HELD", "VALIDATED", "REJECTED"];
const COLOR: Record<string, string> = {
  SETTLED: "#4ecb06", QUEUED: "#cdd6c4", DELAYED: "#e0a458", HELD: "#8c9f82", VALIDATED: "#a9b88f", REJECTED: "#d9694a",
};
const BATCH: { status: string; label: string; color: string }[] = [
  { status: "COMPLETED", label: "Completed", color: "#4ecb06" },
  { status: "FAILED", label: "Failed", color: "#d9694a" },
  { status: "CANCELLED", label: "Cancelled", color: "#9aa59a" },
];

/** Where every payment stands, and how settlement batches ended. Dark card. Real counts only. */
export function SettlementProgress({ counts, batches }: { counts: Record<string, number>; batches: Record<string, number> | null }) {
  const total = Object.values(counts).reduce((a, b) => a + b, 0);
  if (total === 0) return <Empty dark text="No payments yet, so nothing to settle." />;
  const settled = counts.SETTLED ?? 0;
  const pct = Math.round((settled / total) * 100);
  const statuses = ORDER.filter((s) => counts[s]).concat(Object.keys(counts).filter((s) => !ORDER.includes(s)));

  // Donut: one arc per status, separated by a small gap
  const R = 62, C = 2 * Math.PI * R, GAP = statuses.length > 1 ? 3 : 0;
  const arcs = statuses.map((s, i) => {
    const before = statuses.slice(0, i).reduce((sum, t) => sum + (counts[t] / total) * C, 0);
    return { s, dash: Math.max((counts[s] / total) * C - GAP, 0.5), offset: before };
  });
  const batchTotal = batches ? Object.values(batches).reduce((a, b) => a + b, 0) : 0;

  return (
    <div>
      <div className="flex flex-col items-center gap-5 sm:flex-row sm:items-center lg:flex-col xl:flex-row">
        <svg viewBox="0 0 160 160" className="h-40 w-40 shrink-0" role="img" aria-label={`${pct}% of payments settled`}>
          <circle cx="80" cy="80" r={R} fill="none" stroke="rgba(255,255,255,0.07)" strokeWidth="16" />
          {arcs.map((a) => (
            <circle key={a.s} cx="80" cy="80" r={R} fill="none" stroke={COLOR[a.s] ?? "#fff"} strokeWidth="16"
              strokeDasharray={`${a.dash} ${C - a.dash}`} strokeDashoffset={-a.offset} transform="rotate(-90 80 80)" />
          ))}
          <text x="80" y="82" textAnchor="middle" fontSize="34" fontWeight="700" fill="#fff" letterSpacing="-1">{pct}%</text>
          <text x="80" y="102" textAnchor="middle" fontSize="11" fill="rgba(255,255,255,0.5)">settled</text>
        </svg>
        <div className="text-center sm:text-left lg:text-center xl:text-left">
          <p className="tnum text-[40px] font-semibold leading-none tracking-tight">{settled.toLocaleString("en-IN")}</p>
          <p className="mt-2 text-[13px] text-white/50">of {total.toLocaleString("en-IN")} payments settled</p>
        </div>
      </div>

      <ul className="mt-6 space-y-1">
        {statuses.map((s) => (
          <li key={s} className="flex items-center gap-3 rounded-lg px-2 py-1.5 text-[13px] transition-colors hover:bg-white/[0.06]">
            <i className="h-2.5 w-2.5 shrink-0 rounded-full" style={{ background: COLOR[s] ?? "#fff" }} />
            <span className="flex-1 capitalize text-white/75">{s.toLowerCase()}</span>
            <span className="tnum font-semibold">{counts[s]}</span>
            <span className="tnum w-10 text-right text-xs text-white/40">{Math.round((counts[s] / total) * 100)}%</span>
          </li>
        ))}
      </ul>

      {batches && (
        <div className="mt-6 border-t border-white/10 pt-5">
          <div className="flex items-baseline justify-between">
            <p className="text-[11px] font-semibold uppercase tracking-[0.14em] text-white/45">Settlement batches</p>
            <p className="text-xs text-white/40">{batchTotal} total</p>
          </div>
          {batchTotal === 0 ? (
            <p className="mt-3 text-sm text-white/50">No batches have been run yet.</p>
          ) : (
            <div className="mt-3 grid grid-cols-3 gap-2">
              {BATCH.map((b) => (
                <div key={b.status} className="rounded-xl bg-white/[0.06] px-3 py-2.5">
                  <p className="tnum text-xl font-semibold leading-none" style={{ color: b.color }}>{batches[b.status] ?? 0}</p>
                  <p className="mt-1.5 text-[11px] text-white/55">{b.label}</p>
                </div>
              ))}
            </div>
          )}
        </div>
      )}
    </div>
  );
}
