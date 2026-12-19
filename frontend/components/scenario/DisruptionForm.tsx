"use client";

import { useState } from "react";
import { checkDisruption, DISRUPTION_TYPES, TYPE_LABEL, type Disruption, type DisruptionForm, type DisruptionType } from "@/lib/scenario";
import type { FieldError } from "@/lib/http";

export const field = "w-full rounded-xl border border-ink/10 bg-white px-3.5 py-2.5 text-[13.5px] outline-none transition-shadow focus:border-olive/50 focus:ring-4 focus:ring-lime/20";

const ABOUT: Record<DisruptionType, { text: string; icon: string }> = {
  PAYMENT_DELAY: { text: "A waiting payment is held back, then released after some slots.", icon: "M12 7v5l3 2M21 12a9 9 0 1 1-18 0 9 9 0 0 1 18 0z" },
  PAYMENT_FAILURE: { text: "A waiting payment fails for good.", icon: "M6 6l12 12M18 6L6 18" },
  LIQUIDITY_SHOCK: { text: "A bank permanently loses part of its available money.", icon: "M12 3v18M6 9l6-6 6 6" },
  BANK_OUTAGE: { text: "A bank goes offline for some slots, then returns.", icon: "M5 12h14M12 5v14M4 4l16 16" },
  INCREASED_VOLUME: { text: "Extra payments arrive between active banks, generated from the seed.", icon: "M4 18l5-6 4 3 7-9M15 6h5v5" },
};

/** The server names fields as the API does; the form names them for the inputs. */
const SERVER_FIELD: Record<string, string> = { amount_minor: "amount", min_amount_minor: "min_amount", max_amount_minor: "max_amount" };

export type BankOption = { id: string; label: string; available: number | null; active: boolean };
export type PaymentOption = { id: string; label: string };

export function DisruptionTypePicker({ type, onChange }: { type: DisruptionType; onChange: (t: DisruptionType) => void }) {
  return (
    <div role="radiogroup" aria-label="Disruption type" className="grid gap-3 sm:grid-cols-2 xl:grid-cols-3">
      {DISRUPTION_TYPES.map((t) => {
        const on = type === t;
        return (
          <button key={t} type="button" role="radio" aria-checked={on} onClick={() => onChange(t)}
            className={`flex items-start gap-3 rounded-2xl border p-3.5 text-left transition-all ${on ? "border-ink bg-ink text-white shadow-[0_12px_26px_-14px_rgba(2,9,7,0.6)]" : "border-ink/10 bg-white hover:border-olive/40 hover:bg-sage/25"}`}>
            <span className={`mt-0.5 flex h-8 w-8 shrink-0 items-center justify-center rounded-xl ${on ? "bg-lime/20" : "bg-sage/50"}`}>
              <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke={on ? "#4ecb06" : "#5b6a2c"} strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden><path d={ABOUT[t].icon} /></svg>
            </span>
            <span><span className="block text-[13.5px] font-semibold">{TYPE_LABEL[t]}</span><span className={`mt-0.5 block text-[12px] leading-snug ${on ? "text-white/60" : "text-ink/50"}`}>{ABOUT[t].text}</span></span>
          </button>
        );
      })}
    </div>
  );
}

function Label({ text, error, children }: { text: string; error?: string; children: React.ReactNode }) {
  return (
    <label className="block text-[12px] font-semibold text-ink/60">{text}
      <div className="mt-1.5">{children}</div>
      {error && <span role="alert" className="mt-1 block text-[12px] font-medium text-clay">{error}</span>}
    </label>
  );
}

/** The form for one disruption of the chosen type. Checks the input, then hands the request body to onAdd. */
export function DisruptionFormView({ type, horizon, banks, payments, disabledReason, busy, serverFields, onAdd }: {
  type: DisruptionType;
  horizon: number;
  banks: BankOption[];
  payments: PaymentOption[];
  disabledReason: string | null;
  busy: boolean;
  serverFields: FieldError[];
  onAdd: (d: Disruption) => void;
}) {
  const [form, setForm] = useState<DisruptionForm>({ delay_slots: "1", duration_slots: "2", count: "20", min_amount: "100", max_amount: "5000", spread_slots: "3" });
  const [errors, setErrors] = useState<Record<string, string>>({});
  const set = (k: keyof DisruptionForm) => (v: string) => { setForm((f) => ({ ...f, [k]: v })); setErrors((e) => ({ ...e, [k]: "" })); };
  const err = (k: string) => errors[k] || serverFields.find((f) => (SERVER_FIELD[f.field] ?? f.field) === k)?.message;

  const submit = (e: React.FormEvent) => {
    e.preventDefault();
    const r = checkDisruption(type, form, horizon);
    if (!r.ok) { setErrors(r.errors); return; }
    setErrors({});
    onAdd(r.value);
  };

  const bankList = type === "BANK_OUTAGE" ? banks.filter((b) => b.active) : banks;
  const bankSelect = (
    <Label text="Bank" error={err("bank_id")}>
      <select className={field} value={form.bank_id ?? ""} onChange={(e) => set("bank_id")(e.target.value)}>
        <option value="">Choose a bank…</option>
        {bankList.map((b) => <option key={b.id} value={b.id}>{b.label}</option>)}
      </select>
    </Label>
  );
  const paymentSelect = (
    <Label text="Waiting payment" error={err("payment_id")}>
      <select className={field} value={form.payment_id ?? ""} onChange={(e) => set("payment_id")(e.target.value)}>
        <option value="">{payments.length ? "Choose a payment…" : "No waiting payment available"}</option>
        {payments.map((p) => <option key={p.id} value={p.id}>{p.label}</option>)}
      </select>
    </Label>
  );
  const bankBalance = banks.find((b) => b.id === form.bank_id)?.available;

  return (
    <form onSubmit={submit} noValidate className="grid gap-5 sm:grid-cols-2">
      {type === "PAYMENT_DELAY" && (<>
        <div className="sm:col-span-2">{paymentSelect}</div>
        <Label text={`Delay in slots (1 to ${Math.max(horizon - 1, 1)})`} error={err("delay_slots")}>
          <input inputMode="numeric" className={field} value={form.delay_slots ?? ""} onChange={(e) => set("delay_slots")(e.target.value)} />
        </Label>
      </>)}
      {type === "PAYMENT_FAILURE" && <div className="sm:col-span-2">{paymentSelect}</div>}
      {type === "LIQUIDITY_SHOCK" && (<>
        {bankSelect}
        <Label text="Money lost, in rupees" error={err("amount")}>
          <input inputMode="decimal" placeholder="e.g. 2,500.00" className={field} value={form.amount ?? ""} onChange={(e) => set("amount")(e.target.value)} />
        </Label>
        {bankBalance !== undefined && bankBalance !== null && <p className="text-[12px] text-ink/50 sm:col-span-2">The bank has about ₹{Math.floor(bankBalance / 100).toLocaleString("en-IN")} available now. The server checks the amount against the snapshot&apos;s balance.</p>}
      </>)}
      {type === "BANK_OUTAGE" && (<>
        {bankSelect}
        <Label text={`Offline for (slots, 1 to ${horizon})`} error={err("duration_slots")}>
          <input inputMode="numeric" className={field} value={form.duration_slots ?? ""} onChange={(e) => set("duration_slots")(e.target.value)} />
        </Label>
      </>)}
      {type === "INCREASED_VOLUME" && (<>
        <Label text="Number of extra payments (1 to 1,000)" error={err("count")}>
          <input inputMode="numeric" className={field} value={form.count ?? ""} onChange={(e) => set("count")(e.target.value)} />
        </Label>
        <Label text={`Spread over slots (1 to ${horizon})`} error={err("spread_slots")}>
          <input inputMode="numeric" className={field} value={form.spread_slots ?? ""} onChange={(e) => set("spread_slots")(e.target.value)} />
        </Label>
        <Label text="Smallest amount, rupees" error={err("min_amount")}>
          <input inputMode="decimal" className={field} value={form.min_amount ?? ""} onChange={(e) => set("min_amount")(e.target.value)} />
        </Label>
        <Label text="Largest amount, rupees" error={err("max_amount")}>
          <input inputMode="decimal" className={field} value={form.max_amount ?? ""} onChange={(e) => set("max_amount")(e.target.value)} />
        </Label>
      </>)}
      <div className="flex flex-wrap items-center gap-3 sm:col-span-2">
        <button type="submit" disabled={busy || disabledReason !== null}
          className="inline-flex items-center gap-2 rounded-full bg-ink px-5 py-2.5 text-[13.5px] font-semibold text-white transition-colors hover:bg-olive disabled:opacity-40">
          {busy ? "Adding…" : `Add ${TYPE_LABEL[type].toLowerCase()}`}
        </button>
        {disabledReason && <span className="text-xs text-ink/50">{disabledReason}</span>}
      </div>
    </form>
  );
}
