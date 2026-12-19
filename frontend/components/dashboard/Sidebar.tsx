"use client";

import Link from "next/link";
import { usePathname } from "next/navigation";
import { useEffect, useState } from "react";

const WORKSPACE = [
  { href: "/", label: "Overview", icon: "M3 11l9-8 9 8v9a1 1 0 0 1-1 1h-5v-6H9v6H4a1 1 0 0 1-1-1z" },
  { href: "/banks", label: "Banks", icon: "M3 21h18M5 21V9l7-5 7 5v12M9 21v-6h6v6" },
  { href: "/payments", label: "Payments", icon: "M4 8h14l-3-3M20 16H6l3 3" },
  { href: "/clearing", label: "Clearing", icon: "M4 7h10l-3-3M20 17H10l3 3M4 12h16" },
  { href: "/settlement", label: "Settlement", icon: "M5 12l4 4 10-10M4 20h16" },
  { href: "/network", label: "Payment network", icon: "M5 5h2v2H5zM17 5h2v2h-2zM11 17h2v2h-2zM7 6l5 11M17 6l-5 11" },
  { href: "/scenarios", label: "Scenario simulator", icon: "M4 6h10M18 6h2M4 12h4M12 12h8M4 18h12M14 4v4M8 10v4M16 16v4" },
  { href: "/reports", label: "Reports", icon: "M7 3h7l5 5v13H7zM14 3v5h5M10 13h6M10 17h6" },
];
const SYSTEM = [{ href: "/status", label: "System status", icon: "M3 12h4l3-8 4 16 3-8h4" }];

function Brand() {
  return (
    <div className="flex items-center gap-3">
      <svg width="34" height="34" viewBox="0 0 34 34" aria-hidden>
        <rect width="34" height="34" rx="10" fill="#020907" />
        <path d="M7 22c5 0 6-10 10-10s5 10 10 10" fill="none" stroke="#4ecb06" strokeWidth="2.6" strokeLinecap="round" />
        <circle cx="17" cy="12" r="2.2" fill="#f1f2f4" />
      </svg>
      <div className="leading-none">
        <span className="block text-[19px] font-semibold tracking-tight">Tracelane</span>
        <span className="mt-1 block text-[10px] font-medium uppercase tracking-[0.14em] text-ink/40">Clearing engine</span>
      </div>
    </div>
  );
}

function NavLink({ item, active, onNavigate }: { item: { href: string; label: string; icon: string }; active: boolean; onNavigate?: () => void }) {
  return (
    <Link
      href={item.href}
      onClick={onNavigate}
      aria-current={active ? "page" : undefined}
      className={`group relative flex items-center gap-3 rounded-xl px-3.5 py-2.5 text-[14px] font-medium transition-colors ${
        active ? "bg-ink text-white shadow-[0_6px_16px_-8px_rgba(2,9,7,0.6)]" : "text-ink/65 hover:bg-sage/45 hover:text-ink"
      }`}
    >
      {active && <span className="absolute -left-4 top-2.5 h-5 w-1 rounded-r-full bg-lime" aria-hidden />}
      <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke={active ? "#4ecb06" : "currentColor"} strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden>
        <path d={item.icon} />
      </svg>
      {item.label}
    </Link>
  );
}

function NavContent({ onNavigate }: { onNavigate?: () => void }) {
  const path = usePathname();
  return (
    <>
      <nav className="flex flex-col gap-1" aria-label="Main">
        {WORKSPACE.map((item) => <NavLink key={item.href} item={item} active={path === item.href} onNavigate={onNavigate} />)}
      </nav>
      <p className="mt-7 px-3.5 text-[10.5px] font-semibold uppercase tracking-[0.14em] text-ink/35">System</p>
      <nav className="mt-2 flex flex-col gap-1" aria-label="System">
        {SYSTEM.map((item) => <NavLink key={item.href} item={item} active={path === item.href} onNavigate={onNavigate} />)}
      </nav>

      <div className="mt-auto rounded-2xl border border-lime/25 bg-lime-soft/70 p-4">
        <p className="flex items-center gap-2 text-[11px] font-semibold uppercase tracking-wider text-olive">
          <span className="h-1.5 w-1.5 rounded-full bg-lime" aria-hidden /> Simulation
        </p>
        <p className="mt-1.5 text-xs leading-relaxed text-ink/65">Educational only. No real banks, no real money.</p>
      </div>
    </>
  );
}

export function Sidebar() {
  const [open, setOpen] = useState(false);

  useEffect(() => {
    if (!open) return;
    const onKey = (e: KeyboardEvent) => e.key === "Escape" && setOpen(false);
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [open]);

  return (
    <>
      {/* Desktop sidebar */}
      <aside className="sticky top-0 hidden h-screen w-[248px] shrink-0 flex-col border-r border-ink/[0.08] bg-card px-5 py-7 lg:flex print:hidden">
        <div className="px-1.5"><Brand /></div>
        <div className="mt-10 flex flex-1 flex-col"><NavContent /></div>
      </aside>

      {/* Mobile and tablet: top bar + drawer */}
      <header className="sticky top-0 z-30 flex items-center justify-between border-b border-ink/[0.08] bg-card/95 px-4 py-3 backdrop-blur lg:hidden print:hidden">
        <Brand />
        <button
          type="button"
          onClick={() => setOpen(true)}
          aria-label="Open navigation"
          aria-expanded={open}
          aria-controls="mobile-drawer"
          className="flex h-10 w-10 items-center justify-center rounded-xl border border-ink/10 bg-white text-ink transition-colors hover:bg-sage/40"
        >
          <svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" aria-hidden><path d="M4 7h16M4 12h16M4 17h16" /></svg>
        </button>
      </header>

      {open && (
        <div className="fixed inset-0 z-40 lg:hidden" role="dialog" aria-modal="true" aria-label="Navigation">
          <button type="button" aria-label="Close navigation" onClick={() => setOpen(false)} className="absolute inset-0 bg-ink/40" />
          <div id="mobile-drawer" className="absolute inset-y-0 left-0 flex w-[280px] max-w-[85vw] flex-col bg-card px-5 py-6 shadow-2xl">
            <div className="flex items-center justify-between px-1.5">
              <Brand />
              <button type="button" onClick={() => setOpen(false)} aria-label="Close navigation" className="flex h-9 w-9 items-center justify-center rounded-lg text-ink/60 hover:bg-sage/40">
                <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" aria-hidden><path d="M6 6l12 12M18 6L6 18" /></svg>
              </button>
            </div>
            <div className="mt-8 flex flex-1 flex-col pl-0"><NavContent onNavigate={() => setOpen(false)} /></div>
          </div>
        </div>
      )}
    </>
  );
}
