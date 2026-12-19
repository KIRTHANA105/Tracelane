"use client";

import type { ReactNode } from "react";
import { field } from "@/components/scenario/DisruptionForm";

/** A labelled text input with an error line under it. The error is announced and linked to the input. */
export function TextInput({ id, label, hint, value, onChange, error, placeholder, maxLength, mono, inputMode, type = "text", min }: {
  id: string; label: string; hint?: ReactNode; value: string; onChange: (v: string) => void; error?: string; placeholder?: string;
  maxLength?: number; mono?: boolean; inputMode?: "decimal" | "text"; type?: string; min?: string;
}) {
  return (
    <div>
      <label htmlFor={id} className="block text-[12px] font-semibold text-ink/60">{label}</label>
      <input id={id} type={type} className={`${field} mt-1.5 ${mono ? "font-mono" : ""} ${error ? "border-clay/60" : ""}`} value={value} maxLength={maxLength} min={min}
        inputMode={inputMode} placeholder={placeholder} autoComplete="off" aria-invalid={error ? true : undefined} aria-describedby={error ? `${id}-err` : hint ? `${id}-hint` : undefined}
        onChange={(e) => onChange(e.target.value)} />
      {error ? <p id={`${id}-err`} role="alert" className="mt-1 text-[12px] font-medium text-clay">{error}</p>
        : hint ? <p id={`${id}-hint`} className="mt-1 text-[11.5px] leading-snug text-ink/45">{hint}</p> : null}
    </div>
  );
}

export function SelectInput({ id, label, value, onChange, error, hint, children }: {
  id: string; label: string; value: string; onChange: (v: string) => void; error?: string; hint?: ReactNode; children: ReactNode;
}) {
  return (
    <div>
      <label htmlFor={id} className="block text-[12px] font-semibold text-ink/60">{label}</label>
      <select id={id} className={`${field} mt-1.5 ${error ? "border-clay/60" : ""}`} value={value} onChange={(e) => onChange(e.target.value)}
        aria-invalid={error ? true : undefined} aria-describedby={error ? `${id}-err` : undefined}>
        {children}
      </select>
      {error ? <p id={`${id}-err`} role="alert" className="mt-1 text-[12px] font-medium text-clay">{error}</p>
        : hint ? <p className="mt-1 text-[11.5px] leading-snug text-ink/45">{hint}</p> : null}
    </div>
  );
}

/**
 * What happened after a successful submit. A replay (the server recognised the Idempotency-Key and returned the
 * original answer) is shown differently from a new result, so a retry is never mistaken for a second creation.
 */
export function ResultPanel({ title, replayed, idemKey, tone = "ok", children, actions }: {
  title: string; replayed: boolean; idemKey: string | null; tone?: "ok" | "warn"; children?: ReactNode; actions?: ReactNode;
}) {
  const cls = replayed ? "border-ink/15 bg-white" : tone === "warn" ? "border-[#e0a458]/60 bg-[#fbf1dd]" : "border-lime/40 bg-lime-soft/60";
  return (
    <div role="status" className={`rounded-2xl border px-4 py-4 text-[13px] leading-relaxed ${cls}`}>
      {replayed && (
        <p className="mb-2 inline-flex items-center gap-2 rounded-full bg-ink px-3 py-1 text-[11px] font-semibold uppercase tracking-wider text-white">Replayed</p>
      )}
      <p className="text-[14px] font-semibold">{replayed ? "The server had already handled this exact request" : title}</p>
      {replayed && <p className="mt-1 text-ink/70">It recognised the Idempotency-Key and returned the original answer. <b>Nothing new was created or changed.</b></p>}
      {children && <div className="mt-2 text-ink/75">{children}</div>}
      {idemKey && <p className="mt-2 break-all font-mono text-[10.5px] text-ink/40">Idempotency-Key: {idemKey}</p>}
      {actions && <div className="mt-3 flex flex-wrap gap-2">{actions}</div>}
    </div>
  );
}

export const primaryBtn = "rounded-full bg-lime px-5 py-2.5 text-[13.5px] font-bold text-ink shadow-[0_10px_22px_-12px_rgba(78,203,6,0.9)] transition-all hover:brightness-95 disabled:opacity-50";
export const ghostBtn = "rounded-full border border-ink/15 bg-white px-4 py-2 text-xs font-semibold transition-colors hover:bg-sage/40 disabled:opacity-40";
