import type { NetworkResponse } from "@/lib/api";
import { formatMinor, formatMinorShort } from "@/lib/format";
import { Empty } from "./Card";

const TOP = 5;
const AVAILABLE = "#4ecb06";
const OUTGOING = "#5b6a2c";
const SHORT = "#b4553a";

/** Available balance vs open outgoing payments, for the banks with the largest open obligations. */
export function LiquidityBars({ net }: { net: NetworkResponse }) {
  const rows = net.nodes
    .filter((n) => n.has_account && (n.open_outgoing_minor > 0 || n.available_balance_minor > 0))
    .sort((a, b) => Number(b.insufficient_liquidity) - Number(a.insufficient_liquidity) || b.open_outgoing_minor - a.open_outgoing_minor || b.available_balance_minor - a.available_balance_minor)
    .slice(0, TOP);
  if (rows.length === 0) return <Empty text="No bank accounts with a balance yet." />;
  const max = Math.max(...rows.flatMap((r) => [r.available_balance_minor, r.open_outgoing_minor]), 1);

  return (
    <div>
      <div className="mb-4 flex flex-wrap gap-x-5 gap-y-1.5 text-xs text-ink/65">
        <Key color={AVAILABLE} label="Available liquidity" />
        <Key color={OUTGOING} label="Open outgoing payments" />
        <Key color={SHORT} label="Outgoing exceeds available" />
      </div>
      <ul className="space-y-2.5">
        {rows.map((r) => {
          const gap = r.open_outgoing_minor - r.available_balance_minor;
          return (
            <li key={r.bank_id} className={`rounded-2xl px-4 py-3.5 transition-colors ${r.insufficient_liquidity ? "bg-[#f1d4cb]/45 hover:bg-[#f1d4cb]/65" : "hover:bg-sage/30"}`}>
              <div className="flex items-center justify-between gap-3">
                <div className="min-w-0">
                  <span className="text-[13px] font-semibold">{r.bank_code}</span>
                  <span className="ml-2 truncate text-[11.5px] text-ink/45">{r.name.replace("Simulated ", "")}</span>
                </div>
                {r.insufficient_liquidity ? (
                  <span className="shrink-0 rounded-full bg-clay px-2.5 py-0.5 text-[10.5px] font-semibold text-white" title={`Short by ${formatMinor(gap)}`}>Short {formatMinorShort(gap)}</span>
                ) : (
                  <span className="shrink-0 rounded-full bg-lime-soft px-2.5 py-0.5 text-[10.5px] font-semibold text-olive">Covered</span>
                )}
              </div>
              <Line label="Available" value={r.available_balance_minor} max={max} color={AVAILABLE} />
              <Line label="Open outgoing" value={r.open_outgoing_minor} max={max} color={r.insufficient_liquidity ? SHORT : OUTGOING} />
            </li>
          );
        })}
      </ul>
      <p className="mt-4 text-xs leading-relaxed text-ink/50">
        <b className="font-semibold text-ink/70">{net.totals.insufficient_liquidity_bank_count}</b> of {net.snapshot.bank_count} banks cannot cover all of their open outgoing payments. Showing {rows.length}, shortages first.
      </p>
    </div>
  );
}

function Line({ label, value, max, color }: { label: string; value: number; max: number; color: string }) {
  return (
    <div className="mt-3">
      <div className="flex items-baseline justify-between gap-3 text-[12px]">
        <span className="text-ink/55">{label}</span>
        <span className="tnum truncate font-semibold" title={formatMinor(value)}>{formatMinor(value)}</span>
      </div>
      <div className="mt-1.5 h-2.5 overflow-hidden rounded-full bg-ink/[0.07]">
        <div className="h-full rounded-full" style={{ width: `${value > 0 ? Math.max((value / max) * 100, 2) : 0}%`, background: color }} />
      </div>
    </div>
  );
}

function Key({ color, label }: { color: string; label: string }) {
  return <span className="inline-flex items-center gap-2"><i className="h-2.5 w-5 rounded-full" style={{ background: color }} />{label}</span>;
}
