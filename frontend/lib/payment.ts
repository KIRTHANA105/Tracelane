// A payment's detail page: types, which actions its status allows, and plain-language explanations built only
// from what the API returned (status, reason, history, attempts). Pure and unit-tested.

import type { Attempt } from "./clearing.ts";

export type PaymentDetail = {
  id: string;
  external_ref: string;
  payer_bank_id: string;
  payee_bank_id: string;
  amount_minor: number;
  currency: string;
  priority: number;
  deadline_at: string | null;
  status: string;
  status_reason: string | null;
  reversed: boolean;
  created_at: string;
  updated_at: string;
};

export type HistoryEvent = {
  seq: number;
  action: string;
  actor: string;
  from_status: string | null;
  to_status: string;
  status_reason: string | null;
  trigger: string | null;
  note: string | null;
  at: string;
};

export type PaymentAction = "HOLD" | "RELEASE" | "CANCEL";

// docs/api.md "POST /payments/{id}/actions": HOLD from QUEUED or DELAYED, RELEASE from HELD, CANCEL from VALIDATED, QUEUED or HELD.
const FROM: Record<PaymentAction, readonly string[]> = {
  HOLD: ["QUEUED", "DELAYED"],
  RELEASE: ["HELD"],
  CANCEL: ["VALIDATED", "QUEUED", "HELD"],
};
export const PAYMENT_ACTIONS: readonly PaymentAction[] = ["HOLD", "RELEASE", "CANCEL"];

export function availableActions(status: string): PaymentAction[] {
  return PAYMENT_ACTIONS.filter((a) => FROM[a].includes(status));
}

export const ACTION_TEXT: Record<PaymentAction, { label: string; effect: string; confirm: string }> = {
  HOLD: { label: "Hold", effect: "Takes it out of settlement until you release it.", confirm: "Hold this payment" },
  RELEASE: { label: "Release", effect: "Puts it back in the settlement queue.", confirm: "Release this payment" },
  CANCEL: { label: "Cancel", effect: "Rejects it for good. This cannot be undone.", confirm: "Cancel this payment" },
};

/** "INSUFFICIENT_LIQUIDITY: payer SIMB needs 99999, available 30000" -> code and the text after it. */
export function reasonParts(reason: string | null): { code: string | null; text: string } {
  if (reason === null) return { code: null, text: "" };
  const m = /^([A-Z][A-Z0-9_]{2,}):\s*(.*)$/s.exec(reason);
  return m ? { code: m[1], text: m[2] } : { code: null, text: reason };
}

const CODE_MEANING: Record<string, string> = {
  PAYER_BANK_NOT_ACTIVE: "the paying bank is not ACTIVE",
  PAYEE_BANK_NOT_ACTIVE: "the receiving bank is not ACTIVE",
  NO_PAYER_ACCOUNT: "the paying bank has no INR account",
  NO_PAYEE_ACCOUNT: "the receiving bank has no INR account",
  INSUFFICIENT_LIQUIDITY: "the paying bank did not have enough available liquidity at that moment",
  LOCK_TIMEOUT: "another operation was using the payment or an account at that moment",
};

const WHO: Record<string, string> = { OPERATOR_ACTION: "an operator" };

/** One history row as a short title and a detail line. */
export function describeEvent(e: HistoryEvent): { title: string; detail: string } {
  const reason = e.status_reason ? `Reason: ${e.status_reason}` : "";
  const [trigger, sub] = (e.trigger ?? "").split(":");
  if (e.action === "PAYMENT_CREATED") return { title: "Payment received", detail: `Created as ${e.to_status.toLowerCase()}.` };
  if (e.action === "STATUS_REASON_CHANGED") return { title: "Another settlement attempt did not succeed", detail: reason || "The reason for the delay changed." };
  if (e.action === "SETTLEMENT_REVERSED") return { title: "Settlement reversed", detail: "A compensating ledger transaction mirrored the settlement. The status stays settled." };
  if (trigger === "CREATE_VALIDATION") return { title: e.to_status === "REJECTED" ? "Rejected on creation" : "Validated", detail: e.to_status === "REJECTED" ? reason : "The request and the banks passed the checks." };
  if (trigger === "CREATE_ENQUEUE") return { title: "Placed in the settlement queue", detail: e.to_status === "REJECTED" ? reason : "Waiting for a batch run." };
  if (trigger === "OPERATOR_ACTION") {
    const verb = sub === "HOLD" ? "Put on hold" : sub === "RELEASE" ? "Released" : sub === "CANCEL" ? "Cancelled" : "Changed";
    return { title: `${verb} by ${WHO.OPERATOR_ACTION}`, detail: reason };
  }
  if (trigger === "SETTLEMENT_ATTEMPT") {
    if (e.to_status === "SETTLED") return { title: "Settled", detail: "Balanced ledger entries moved the money in the same database transaction." };
    if (e.to_status === "DELAYED") return { title: "Settlement attempted, not settled", detail: reason || "It waits for another attempt." };
    return { title: `Settlement attempt: now ${e.to_status.toLowerCase()}`, detail: reason };
  }
  if (trigger === "LEDGER_COMPENSATION") return { title: "Settlement corrected", detail: reason };
  return { title: `${(e.from_status ?? "new").toLowerCase()} to ${e.to_status.toLowerCase()}`, detail: reason };
}

/**
 * What the status means, in plain language, and what can be done about it. It uses only fields the API returned:
 * nothing is inferred about causes the API did not report.
 */
export function explain(p: PaymentDetail, history: readonly HistoryEvent[], attempts: readonly Attempt[]): { headline: string; lines: string[] } {
  const lastAttempt = attempts.length > 0 ? attempts[attempts.length - 1] : null;
  const lastEvent = history.length > 0 ? history[history.length - 1] : null;
  const { code, text } = reasonParts(p.status_reason);
  const lines: string[] = [];
  const tried = attempts.length === 0 ? "No settlement attempt has been made yet." : `${attempts.length} settlement attempt${attempts.length === 1 ? "" : "s"} so far.`;

  switch (p.status) {
    case "QUEUED":
      lines.push("It is in the settlement queue. It settles when a batch that contains it is run and the paying bank has enough available liquidity.");
      lines.push(tried);
      return { headline: "Waiting to be settled", lines };
    case "DELAYED": {
      lines.push("A settlement attempt did not succeed, so it waits and is tried again in the next pass or batch run.");
      const r = reasonParts(lastAttempt?.reason ?? p.status_reason);
      if (r.code) lines.push(`Last reason: ${CODE_MEANING[r.code] ?? r.code.toLowerCase().replaceAll("_", " ")}${r.text ? ` (${r.text})` : ""}.`);
      else if (r.text) lines.push(`Last reason: ${r.text}`);
      lines.push(tried);
      return { headline: "Attempted, not settled yet", lines };
    }
    case "HELD":
      lines.push("An operator put it on hold, so settlement skips it. It stays out of every batch until it is released or cancelled.");
      if (p.status_reason) lines.push(`Reason given: ${p.status_reason}`);
      return { headline: "On hold", lines };
    case "SETTLED": {
      const won = attempts.find((a) => a.result === "SETTLED");
      lines.push("The money moved: balanced ledger entries were written in the same database transaction as the status change.");
      if (won) lines.push(`It settled in pass ${won.pass_no} of its batch, on attempt ${won.attempt_no}.`);
      if (p.reversed) lines.push("Its settlement was later corrected by a compensating ledger transaction. The status stays SETTLED; the history shows the reversal.");
      return { headline: p.reversed ? "Settled, then reversed" : "Settled", lines };
    }
    case "REJECTED": {
      const byOperator = lastEvent?.trigger?.startsWith("OPERATOR_ACTION") ?? false;
      if (byOperator) {
        lines.push("An operator cancelled it. A rejected payment is final and never settles.");
        if (p.status_reason) lines.push(`Reason given: ${p.status_reason}`);
      } else {
        lines.push(code ? `It was rejected when it was created because ${CODE_MEANING[code] ?? code.toLowerCase().replaceAll("_", " ")}.` : "It was rejected when it was created.");
        if (text) lines.push(`Server message: ${text}`);
        lines.push("A rejected payment is final. Fix the cause and submit a new payment with a new reference.");
      }
      return { headline: "Rejected", lines };
    }
    case "FAILED":
      lines.push("It failed and is final: it will not be attempted again.");
      if (p.status_reason) lines.push(`Reason: ${p.status_reason}`);
      return { headline: "Failed", lines };
    case "VALIDATED":
      lines.push("It passed validation and is about to be queued. It normally stays here for a moment only.");
      return { headline: "Validated", lines };
    default:
      lines.push("It was received and is being checked.");
      return { headline: p.status.charAt(0) + p.status.slice(1).toLowerCase(), lines };
  }
}
