"use client";

import { useState, type FormEvent } from "react";
import Link from "next/link";
import type { Bank } from "@/lib/api";
import { formatMinor } from "@/lib/format";
import { PAYMENT_FIELDS, validatePayment, type Errors } from "@/lib/forms";
import { parseRupees } from "@/lib/money";
import { reasonParts, type PaymentDetail } from "@/lib/payment";
import { useSubmit } from "@/lib/useSubmit";
import { ProblemBanner } from "@/components/states";
import { ResultPanel, SelectInput, TextInput, ghostBtn, primaryBtn } from "@/components/forms/Inputs";

const PRIORITIES: [string, string][] = [["1", "1 · lowest"], ["2", "2"], ["3", "3 · normal"], ["4", "4"], ["5", "5 · most urgent"]];

/**
 * Create a payment. Amounts are typed in rupees and sent as integer paise (string/BigInt conversion, no float maths).
 * The form checks the main rules itself; whatever the server still refuses is shown under the same inputs.
 * Submitting an unchanged form again re-sends the same Idempotency-Key: the server replays the original payment.
 */
export function CreatePaymentForm({ banks, onDone }: { banks: Bank[]; onDone: () => void }) {
  const participants = banks.filter((b) => !b.is_system);
  const [input, setInput] = useState({ externalRef: "", payer: "", payee: "", amount: "", priority: "3", deadline: "" });
  const [local, setLocal] = useState<Errors>({});
  const h = useSubmit<PaymentDetail>(PAYMENT_FIELDS);
  const set = (k: keyof typeof input) => (v: string) => { setInput((o) => ({ ...o, [k]: v })); setLocal((e) => ({ ...e, [k]: "" })); h.clearProblem(); };
  const err = (k: string) => local[k] || h.serverErrors[k] || undefined;
  const amount = parseRupees(input.amount);
  const label = (b: Bank) => `${b.bank_code}${b.status === "ACTIVE" ? "" : ` (${b.status.toLowerCase()})`} · ${b.name.replace("Simulated ", "")}`;

  const onSubmit = async (e: FormEvent) => {
    e.preventDefault();
    const v = validatePayment(input, Date.now());
    setLocal(v.errors);
    if (!v.body) return;
    const d = await h.submit("/payments", v.body, { idempotent: true });
    if (d) onDone();
  };

  const another = () => { h.reset(); setInput((o) => ({ ...o, externalRef: "", amount: "", deadline: "" })); setLocal({}); };
  const p = h.done?.body;
  const rejected = p?.status === "REJECTED";

  return (
    <form onSubmit={onSubmit} noValidate aria-label="Create a payment" className="grid gap-5">
      <div className="grid gap-4 md:grid-cols-2">
        <TextInput id="pay-ref" label="External reference" value={input.externalRef} onChange={set("externalRef")} error={err("externalRef")} mono maxLength={100}
          placeholder="e.g. INV-2026-0042" hint="Unique per paying bank." />
        <TextInput id="pay-amount" label="Amount (₹)" value={input.amount} onChange={set("amount")} error={err("amount")} inputMode="decimal" placeholder="e.g. 1,500.50"
          hint={amount.ok ? <>Sent as <b className="tnum">{amount.minor}</b> paise ({formatMinor(amount.minor)}).</> : "Rupees with up to two decimals."} />
        <SelectInput id="pay-payer" label="Paying bank" value={input.payer} onChange={set("payer")} error={err("payer")}>
          <option value="">Choose a bank…</option>
          {participants.map((b) => <option key={b.id} value={b.id}>{label(b)}</option>)}
        </SelectInput>
        <SelectInput id="pay-payee" label="Receiving bank" value={input.payee} onChange={set("payee")} error={err("payee")}>
          <option value="">Choose a bank…</option>
          {participants.map((b) => <option key={b.id} value={b.id}>{label(b)}</option>)}
        </SelectInput>
        <SelectInput id="pay-priority" label="Priority" value={input.priority} onChange={set("priority")} error={err("priority")}>
          {PRIORITIES.map(([v, t]) => <option key={v} value={v}>{t}</option>)}
        </SelectInput>
        <TextInput id="pay-deadline" label="Deadline (optional)" type="datetime-local" value={input.deadline} onChange={set("deadline")} error={err("deadline")}
          hint="Your local time. Must be in the future." />
      </div>

      {h.otherFields.length > 0 && <p role="alert" className="text-[12.5px] font-medium text-clay">{h.otherFields.map((f) => `${f.field}: ${f.message}`).join(" · ")}</p>}
      {h.problem && <ProblemBanner problem={h.problem} problemKey={h.problemKey} onRetry={() => void onSubmit({ preventDefault() {} } as FormEvent)} />}
      {h.failure?.kind === "http" && h.failure.code === "duplicate_payment" && typeof h.failure.details.existing_payment_id === "string" && (
        <p className="text-[13px]"><Link href={`/payments/${h.failure.details.existing_payment_id}`} className="font-semibold text-olive underline underline-offset-2">Open the existing payment</Link></p>
      )}

      <div className="flex flex-wrap items-center gap-3">
        <button type="submit" disabled={h.busy} className={primaryBtn}>{h.busy ? "Creating…" : "Create payment"}</button>
        <span className="text-xs text-ink/45">Safe to press twice: the same request is never created twice.</span>
      </div>

      {h.done && p && (
        <ResultPanel replayed={h.done.replayed} idemKey={h.done.key} tone={rejected ? "warn" : "ok"}
          title={rejected ? `Payment ${p.external_ref} was created, but rejected` : `Payment ${p.external_ref} created`}
          actions={<>
            <Link href={`/payments/${p.id}`} className={ghostBtn}>Open payment</Link>
            <button type="button" onClick={another} className={ghostBtn}>Start another</button>
          </>}>
          <p>Status: <b>{p.status.toLowerCase()}</b> · {formatMinor(p.amount_minor)} · priority {p.priority}</p>
          {rejected && <p className="mt-1">{reasonParts(p.status_reason).text || p.status_reason}. A rejected payment is final; fix the cause and submit a new one.</p>}
          {!h.done.replayed && <p className="mt-1 text-[12px] text-ink/55">Press “Create payment” again without changing anything to see a safe replay. Change a field, or use Start another, for a new payment.</p>}
        </ResultPanel>
      )}
    </form>
  );
}
