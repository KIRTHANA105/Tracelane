// Field-level checks for the forms. They mirror the server's rules so most mistakes are caught before a request;
// the server stays the authority and its field errors are always shown under the same inputs (mapServerFields).
// Money is typed in rupees and converted with parseRupees (string and BigInt arithmetic, no float maths).

import type { FieldError } from "./http.ts";
import { parseRupees } from "./money.ts";

export type Errors = Record<string, string>;

const chars = (s: string): number => Array.from(s).length; // the server counts characters, not UTF-16 units

export function validateBank(i: { code: string; name: string }): { errors: Errors; body: { bank_code: string; name: string } | null } {
  const errors: Errors = {};
  const code = i.code.trim();
  const name = i.name.trim();
  if (!/^[A-Za-z0-9]{4,11}$/.test(code)) errors.code = "Use 4 to 11 letters or digits, no spaces.";
  if (chars(name) < 1 || chars(name) > 200) errors.name = "Enter a name of 1 to 200 characters.";
  return Object.keys(errors).length ? { errors, body: null } : { errors, body: { bank_code: code.toUpperCase(), name } };
}

export type PaymentInput = { externalRef: string; payer: string; payee: string; amount: string; priority: string; deadline: string };
export type PaymentBody = {
  external_ref: string; payer_bank_id: string; payee_bank_id: string; amount_minor: number; currency: "INR"; priority: number; deadline_at?: string;
};

/** A "datetime-local" value (local time, "2026-12-31T17:00") as a UTC RFC 3339 timestamp, or null if it is not one. */
export function deadlineToIso(local: string): string | null {
  if (!/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}(:\d{2})?$/.test(local)) return null;
  const d = new Date(local);
  return Number.isNaN(d.getTime()) ? null : d.toISOString();
}

/** `now` is epoch milliseconds, passed in so the check is testable (and never read during render). */
export function validatePayment(i: PaymentInput, now: number): { errors: Errors; body: PaymentBody | null } {
  const errors: Errors = {};
  const ref = i.externalRef.trim();
  // Control characters are checked by the server only, which answers with a field error shown under this input.
  if (chars(ref) < 1 || chars(ref) > 100) errors.externalRef = "Enter a reference of 1 to 100 characters.";
  if (i.payer === "") errors.payer = "Choose the paying bank.";
  if (i.payee === "") errors.payee = "Choose the receiving bank.";
  if (i.payer !== "" && i.payer === i.payee) errors.payee = "The receiving bank must differ from the paying bank.";
  const money = parseRupees(i.amount);
  if (!money.ok) errors.amount = money.error;
  const priority = Number(i.priority);
  if (!/^[1-5]$/.test(i.priority)) errors.priority = "Choose a priority from 1 (lowest) to 5 (most urgent).";
  let deadline: string | undefined;
  if (i.deadline.trim() !== "") {
    const iso = deadlineToIso(i.deadline.trim());
    if (iso === null) errors.deadline = "Enter a date and time, or leave it empty.";
    else if (new Date(iso).getTime() <= now) errors.deadline = "The deadline must be in the future.";
    else deadline = iso;
  }
  if (Object.keys(errors).length || !money.ok) return { errors, body: null };
  const body: PaymentBody = { external_ref: ref, payer_bank_id: i.payer, payee_bank_id: i.payee, amount_minor: money.minor, currency: "INR", priority };
  if (deadline) body.deadline_at = deadline;
  return { errors, body };
}

export type LiquidityBody = { direction: "TOP_UP" | "WITHDRAW"; amount_minor: number; reason: string };

export function validateLiquidity(i: { accountId: string; direction: string; amount: string; reason: string }): { errors: Errors; body: LiquidityBody | null } {
  const errors: Errors = {};
  if (i.accountId === "") errors.account = "Choose an account.";
  if (i.direction !== "TOP_UP" && i.direction !== "WITHDRAW") errors.direction = "Choose top up or withdraw.";
  const money = parseRupees(i.amount);
  if (!money.ok) errors.amount = money.error;
  const reason = i.reason.trim();
  if (chars(reason) < 1 || chars(reason) > 500) errors.reason = "Give a reason of 1 to 500 characters.";
  if (Object.keys(errors).length || !money.ok) return { errors, body: null };
  return { errors, body: { direction: i.direction as LiquidityBody["direction"], amount_minor: money.minor, reason } };
}

/** The reason for a payment or batch action, 1 to 500 characters. Returns the trimmed text or an error. */
export function validateReason(text: string): { ok: true; reason: string } | { ok: false; error: string } {
  const reason = text.trim();
  return chars(reason) >= 1 && chars(reason) <= 500 ? { ok: true, reason } : { ok: false, error: "Give a reason of 1 to 500 characters." };
}

/** Server field names -> the form's input names. Fields the form has no input for are returned in `rest`. */
export function mapServerFields(fields: readonly FieldError[], map: Record<string, string>): { byInput: Errors; rest: FieldError[] } {
  const byInput: Errors = {};
  const rest: FieldError[] = [];
  for (const f of fields) {
    const input = map[f.field];
    if (input === undefined) rest.push(f);
    else byInput[input] = byInput[input] ? `${byInput[input]}; ${f.message}` : f.message;
  }
  return { byInput, rest };
}

export const BANK_FIELDS = { bank_code: "code", name: "name", status: "status" };
export const PAYMENT_FIELDS = {
  external_ref: "externalRef", payer_bank_id: "payer", payee_bank_id: "payee", amount_minor: "amount", priority: "priority", deadline_at: "deadline",
};
export const LIQUIDITY_FIELDS = { amount_minor: "amount", reason: "reason", direction: "direction" };
