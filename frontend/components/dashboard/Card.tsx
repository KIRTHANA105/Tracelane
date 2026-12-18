import type { ReactNode } from "react";

export function Card({ title, subtitle, children, className = "", dark = false, aside }: {
  title: string; subtitle?: string; children: ReactNode; className?: string; dark?: boolean; aside?: ReactNode;
}) {
  return (
    <section
      className={`min-w-0 rounded-[26px] border p-5 transition-shadow duration-200 sm:p-7 ${
        dark
          ? "border-ink bg-ink text-white shadow-[0_18px_40px_-18px_rgba(2,9,7,0.55)]"
          : "border-ink/[0.08] bg-card shadow-[var(--shadow-soft)] hover:shadow-[var(--shadow-lift)]"
      } ${className}`}
    >
      <div className="flex items-start justify-between gap-4">
        <div className="min-w-0">
          <h2 className="text-[17px] font-semibold leading-tight tracking-tight">{title}</h2>
          {subtitle && <p className={`mt-1 text-[13px] ${dark ? "text-white/50" : "text-ink/50"}`}>{subtitle}</p>}
        </div>
        {aside}
      </div>
      <div className="mt-6">{children}</div>
    </section>
  );
}

export function Empty({ text, dark = false }: { text: string; dark?: boolean }) {
  return (
    <div className={`flex min-h-32 items-center justify-center rounded-2xl border border-dashed px-6 py-8 text-center text-sm ${dark ? "border-white/20 text-white/55" : "border-ink/15 text-ink/50"}`}>
      {text}
    </div>
  );
}
