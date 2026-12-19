"use client";

import { useState } from "react";
import { validateReason } from "@/lib/forms";
import { describeFailure, request, type Readable } from "@/lib/http";
import { ACTION_TEXT, availableActions, type PaymentAction, type PaymentDetail } from "@/lib/payment";
import { ProblemBanner } from "@/components/states";
import { field } from "@/components/scenario/DisruptionForm";

/**
 * HOLD, RELEASE and CANCEL for a payment, offered only where its status allows them. Each needs a reason
 * (1 to 500 characters). A 409 (the payment is not in a state that allows the action, or it changed while the
 * request ran) is explained, and the payment is reloaded so the screen shows what is true now.
 */
export function PaymentActions({ payment, onChanged }: { payment: PaymentDetail; onChanged: () => void }) {
  const actions = availableActions(payment.status);
  const [picked, setPicked] = useState<PaymentAction | null>(null);
  const [reason, setReason] = useState("");
  const [reasonError, setReasonError] = useState("");
  const [busy, setBusy] = useState(false);
  const [problem, setProblem] = useState<{ readable: Readable; key: number } | null>(null);
  const [notice, setNotice] = useState<string | null>(null);

  const submit = async () => {
    if (picked === null) return;
    const r = validateReason(reason);
    if (!r.ok) { setReasonError(r.error); return; }
    setReasonError(""); setProblem(null); setNotice(null); setBusy(true);
    const res = await request<PaymentDetail>("POST", `/payments/${payment.id}/actions`, { action: picked, reason: r.reason });
    setBusy(false);
    if (!res.ok) {
      setProblem({ readable: describeFailure(res.failure), key: Date.now() });
      if (res.failure.kind === "http" && (res.failure.status === 409 || res.failure.status === 404)) { setPicked(null); onChanged(); }
      return;
    }
    setNotice(`${ACTION_TEXT[picked].label === "Cancel" ? "Cancelled" : picked === "HOLD" ? "Held" : "Released"}: the payment is now ${res.body.status.toLowerCase()}.`);
    setPicked(null); setReason("");
    onChanged();
  };

  return (
    <div>
      {actions.length === 0 ? (
        <p className="text-[13px] leading-relaxed text-ink/55">No action is available for a payment that is {payment.status.toLowerCase()}.</p>
      ) : (
        <div className="flex flex-wrap gap-2.5" role="group" aria-label="Payment actions">
          {actions.map((a) => (
            <button key={a} type="button" disabled={busy} aria-pressed={picked === a} onClick={() => { setPicked(picked === a ? null : a); setReasonError(""); }}
              className={`rounded-full px-5 py-2.5 text-[13.5px] font-semibold transition-colors disabled:opacity-50 ${
                picked === a ? "bg-ink text-white" : a === "CANCEL" ? "border border-clay/40 bg-white text-clay hover:bg-[#f6e0d8]" : "border border-ink/15 bg-white hover:bg-sage/40"}`}>
              {ACTION_TEXT[a].label}
            </button>
          ))}
        </div>
      )}

      {picked && (
        <div className="mt-4 rounded-2xl border border-ink/10 bg-white p-4">
          <p className="text-[13px] font-semibold">{ACTION_TEXT[picked].confirm}</p>
          <p className="mt-0.5 text-[12px] text-ink/55">{ACTION_TEXT[picked].effect}</p>
          <label htmlFor="action-reason" className="mt-3 block text-[12px] font-semibold text-ink/60">Reason</label>
          <input id="action-reason" className={`${field} mt-1.5`} value={reason} maxLength={500} placeholder="Why? (recorded in the history)" autoComplete="off"
            aria-invalid={reasonError ? true : undefined} onChange={(e) => { setReason(e.target.value); setReasonError(""); }}
            onKeyDown={(e) => { if (e.key === "Enter") { e.preventDefault(); void submit(); } }} />
          {reasonError && <p role="alert" className="mt-1 text-[12px] font-medium text-clay">{reasonError}</p>}
          <div className="mt-3 flex gap-2">
            <button type="button" disabled={busy} onClick={() => void submit()}
              className={`rounded-full px-4 py-2 text-xs font-semibold text-white transition-colors disabled:opacity-40 ${picked === "CANCEL" ? "bg-clay hover:brightness-95" : "bg-ink hover:bg-olive"}`}>
              {busy ? "Working…" : ACTION_TEXT[picked].confirm}
            </button>
            <button type="button" disabled={busy} onClick={() => { setPicked(null); setReasonError(""); }} className="rounded-full border border-ink/15 bg-white px-4 py-2 text-xs font-semibold transition-colors hover:bg-sage/40">Never mind</button>
          </div>
        </div>
      )}
      {notice && <p role="status" className="mt-4 rounded-xl bg-lime-soft px-3.5 py-2.5 text-[13px] font-medium text-olive">{notice}</p>}
      {problem && <div className="mt-4"><ProblemBanner problem={problem.readable} problemKey={problem.key} onRetry={() => void submit()} /></div>}
    </div>
  );
}
