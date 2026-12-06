import type { ReactNode } from "react";

export type Tone = "ok" | "fail" | "pending";

const toneStyles: Record<Tone, { dot: string; label: string; text: string }> = {
  ok: { dot: "bg-emerald-600", label: "text-emerald-700", text: "Operational" },
  fail: { dot: "bg-red-600", label: "text-red-700", text: "Failing" },
  pending: { dot: "bg-slate-400", label: "text-slate-500", text: "Checking…" },
};

export function StatusCard({
  title,
  endpoint,
  tone,
  httpStatus,
  children,
}: {
  title: string;
  endpoint: string;
  tone: Tone;
  httpStatus?: number;
  children?: ReactNode;
}) {
  const s = toneStyles[tone];
  return (
    <section className="rounded-md border border-slate-200 bg-white p-5 shadow-sm">
      <div className="flex items-start justify-between gap-4">
        <div>
          <h2 className="text-sm font-semibold text-slate-900">{title}</h2>
          <p className="mt-0.5 font-mono text-xs text-slate-500">GET {endpoint}</p>
        </div>
        <div className="flex items-center gap-2">
          <span className={`h-2.5 w-2.5 rounded-full ${s.dot}`} aria-hidden />
          <span className={`text-sm font-medium ${s.label}`}>{s.text}</span>
          {httpStatus !== undefined && (
            <span className="rounded bg-slate-100 px-1.5 py-0.5 font-mono text-xs text-slate-600">HTTP {httpStatus}</span>
          )}
        </div>
      </div>
      {children && <div className="mt-4 text-sm text-slate-700">{children}</div>}
    </section>
  );
}
