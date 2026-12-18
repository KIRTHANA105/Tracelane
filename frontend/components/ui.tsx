import type { ReactNode } from "react";
import type { Live } from "@/lib/live";
import { failures } from "@/lib/live";
import { PILL } from "@/components/dashboard/RecentPayments";

/** Page frame shared by every screen: same header rhythm as the Overview. */
export function Page({ eyebrow, title, summary, right, children }: {
  eyebrow: string; title: string; summary?: ReactNode; right?: ReactNode; children: ReactNode;
}) {
  return (
    <main className="mx-auto w-full max-w-[1240px] px-4 py-6 sm:px-8 sm:py-9 lg:px-10">
      <header className="flex flex-col gap-5 sm:flex-row sm:items-end sm:justify-between">
        <div className="min-w-0">
          <p className="text-[12px] font-semibold uppercase tracking-[0.16em] text-olive">{eyebrow}</p>
          <h1 className="mt-2 text-[34px] font-semibold leading-[1.05] tracking-[-0.03em] sm:text-[44px]">{title}</h1>
          {summary && <p className="mt-2.5 max-w-xl text-[15px] leading-snug text-ink/55">{summary}</p>}
        </div>
        {right && <div className="flex flex-row flex-wrap items-center gap-3 sm:flex-col sm:items-end sm:gap-1.5">{right}</div>}
      </header>
      {children}
    </main>
  );
}

export function LiveBadge({ live }: { live: Live }) {
  const bad = failures(live);
  const [cls, dot, text] = live.loading
    ? ["bg-sage/50 text-ink/60", "bg-sage-deep", "Loading live data…"]
    : bad.length > 0
      ? ["bg-[#f6e3c4] text-[#8a5a12]", "bg-[#e0a458]", "Some data unavailable"]
      : ["bg-lime-soft text-olive", "bg-lime", "Live data"];
  return (
    <>
      <span className={`inline-flex items-center gap-2 rounded-full px-3.5 py-1.5 text-[13px] font-semibold ${cls}`}><i className={`h-2 w-2 rounded-full ${dot}`} />{text}</span>
      {live.at && <span className="text-xs text-ink/40">Updated {live.at.toLocaleTimeString("en-IN")}</span>}
    </>
  );
}

export function StatusPill({ status, reversed }: { status: string; reversed?: boolean }) {
  const st = PILL[status] ?? PILL.QUEUED;
  return (
    <span className={`inline-flex items-center gap-1.5 whitespace-nowrap rounded-full px-2.5 py-1 text-[11px] font-semibold ${st.cls}`}>
      <i className={`h-1.5 w-1.5 rounded-full ${st.dot}`} />{status.toLowerCase()}{reversed ? " · reversed" : ""}
    </span>
  );
}

export function DemoBadge({ children = "DEMO" }: { children?: ReactNode }) {
  return <span className="inline-flex items-center rounded-md border border-[#e0a458]/60 bg-[#fbf1dd] px-2 py-0.5 text-[10.5px] font-bold uppercase tracking-wider text-[#8a5a12]">{children}</span>;
}

export function Notice({ tone = "demo", children }: { tone?: "demo" | "info"; children: ReactNode }) {
  return (
    <div role="status" className={`flex items-start gap-3 rounded-2xl border px-4 py-3 text-[13px] leading-relaxed ${tone === "demo" ? "border-[#e0a458]/50 bg-[#fbf1dd] text-[#6f4a10]" : "border-ink/10 bg-white text-ink/70"}`}>
      {tone === "demo" && <DemoBadge />}
      <div className="min-w-0">{children}</div>
    </div>
  );
}

export function Chip({ active, onClick, children }: { active: boolean; onClick: () => void; children: ReactNode }) {
  return (
    <button type="button" onClick={onClick} aria-pressed={active}
      className={`rounded-full px-3.5 py-1.5 text-[12.5px] font-semibold transition-colors ${active ? "bg-ink text-white" : "bg-sage/45 text-ink/70 hover:bg-sage/70"}`}>
      {children}
    </button>
  );
}

export function SearchBox({ value, onChange, placeholder }: { value: string; onChange: (v: string) => void; placeholder: string }) {
  return (
    <label className="relative block">
      <span className="sr-only">{placeholder}</span>
      <svg className="pointer-events-none absolute left-3.5 top-1/2 -translate-y-1/2 text-ink/35" width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" aria-hidden><circle cx="11" cy="11" r="7" /><path d="M20 20l-3.5-3.5" /></svg>
      <input value={value} onChange={(e) => onChange(e.target.value)} placeholder={placeholder}
        className="w-full rounded-full border border-ink/10 bg-white py-2.5 pl-10 pr-4 text-[13.5px] outline-none transition-shadow placeholder:text-ink/35 focus:border-olive/50 focus:ring-4 focus:ring-lime/20" />
    </label>
  );
}

export const th = "px-3 pb-3 text-left text-[10.5px] font-semibold uppercase tracking-[0.12em] text-ink/40";
