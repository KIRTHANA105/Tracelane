"use client";

import { useState, type FormEvent } from "react";
import type { Account, Bank } from "@/lib/api";
import { formatMinor } from "@/lib/format";
import { BANK_FIELDS, LIQUIDITY_FIELDS, validateBank, validateLiquidity, type Errors } from "@/lib/forms";
import { parseRupees } from "@/lib/money";
import { useSubmit } from "@/lib/useSubmit";
import { Empty } from "@/components/dashboard/Card";
import { ProblemBanner } from "@/components/states";
import { Chip } from "@/components/ui";
import { ResultPanel, SelectInput, TextInput, ghostBtn, primaryBtn } from "@/components/forms/Inputs";

type Tab = "bank" | "account" | "liquidity";

/** The three forms of the Banks page: new bank, open an account, move liquidity. Each calls the real API. */
export function ManageBanks({ banks, accounts, onChanged }: { banks: Bank[]; accounts: Account[]; onChanged: () => void }) {
  const [tab, setTab] = useState<Tab | null>(null);
  const [accountFor, setAccountFor] = useState("");
  const toggle = (t: Tab) => setTab((cur) => (cur === t ? null : t));
  return (
    <div>
      <div className="flex flex-wrap gap-2" role="group" aria-label="Manage banks">
        <Chip active={tab === "bank"} onClick={() => toggle("bank")}>New bank</Chip>
        <Chip active={tab === "account"} onClick={() => toggle("account")}>Open an account</Chip>
        <Chip active={tab === "liquidity"} onClick={() => toggle("liquidity")}>Top up or withdraw</Chip>
      </div>
      {tab === null && <p className="mt-4 text-[13px] text-ink/50">Add a bank, give it an INR account, then move simulated money in or out of the account. Everything here is simulated.</p>}
      <div className="mt-5">
        {tab === "bank" && <CreateBankForm onDone={onChanged} onOpenAccount={(id) => { setAccountFor(id); setTab("account"); }} />}
        {tab === "account" && <OpenAccountForm banks={banks} accounts={accounts} presetBank={accountFor} onDone={onChanged} />}
        {tab === "liquidity" && <LiquidityForm banks={banks} accounts={accounts} onDone={onChanged} />}
      </div>
    </div>
  );
}

function CreateBankForm({ onDone, onOpenAccount }: { onDone: () => void; onOpenAccount: (bankId: string) => void }) {
  const [input, setInput] = useState({ code: "", name: "", status: "ACTIVE" });
  const [local, setLocal] = useState<Errors>({});
  const h = useSubmit<Bank>(BANK_FIELDS);
  const set = (k: keyof typeof input) => (v: string) => { setInput((o) => ({ ...o, [k]: v })); setLocal((e) => ({ ...e, [k]: "" })); h.clearProblem(); };
  const err = (k: string) => local[k] || h.serverErrors[k] || undefined;
  const onSubmit = async (e: FormEvent) => {
    e.preventDefault();
    const v = validateBank(input);
    setLocal(v.errors);
    if (!v.body) return;
    const d = await h.submit("/banks", { ...v.body, status: input.status });
    if (d) onDone();
  };
  const b = h.done?.body;
  return (
    <form onSubmit={onSubmit} noValidate aria-label="Create a bank" className="grid gap-5">
      <div className="grid gap-4 md:grid-cols-3">
        <TextInput id="bank-code" label="Bank code" value={input.code} onChange={set("code")} error={err("code")} mono maxLength={11} placeholder="e.g. NORTHB" hint="4 to 11 letters or digits. Stored in capitals." />
        <TextInput id="bank-name" label="Name" value={input.name} onChange={set("name")} error={err("name")} maxLength={200} placeholder="e.g. Simulated North Bank" />
        <SelectInput id="bank-status" label="Status" value={input.status} onChange={set("status")} error={err("status")} hint="Only an active bank can send or receive payments.">
          <option value="ACTIVE">active</option><option value="PAUSED">paused</option><option value="OFFLINE">offline</option>
        </SelectInput>
      </div>
      {h.problem && <ProblemBanner problem={h.problem} problemKey={h.problemKey} />}
      <div><button type="submit" disabled={h.busy} className={primaryBtn}>{h.busy ? "Creating…" : "Create bank"}</button></div>
      {b && (
        <ResultPanel replayed={false} idemKey={null} title={`Bank ${b.bank_code} created`}
          actions={<button type="button" onClick={() => onOpenAccount(b.id)} className={ghostBtn}>Open an account for it</button>}>
          <p>{b.name} · {b.status.toLowerCase()}. It cannot send or receive payments until it has an INR account.</p>
        </ResultPanel>
      )}
    </form>
  );
}

function OpenAccountForm({ banks, accounts, presetBank, onDone }: { banks: Bank[]; accounts: Account[]; presetBank: string; onDone: () => void }) {
  const have = new Set(accounts.filter((a) => a.kind === "PARTICIPANT").map((a) => a.bank_id));
  const open = banks.filter((b) => !b.is_system && !have.has(b.id));
  const [bankId, setBankId] = useState(presetBank);
  const [local, setLocal] = useState<Errors>({});
  const h = useSubmit<Account>({ bank_id: "bank", currency: "bank" });
  const onSubmit = async (e: FormEvent) => {
    e.preventDefault();
    if (bankId === "") { setLocal({ bank: "Choose a bank." }); return; }
    setLocal({});
    const d = await h.submit("/accounts", { bank_id: bankId, currency: "INR" });
    if (d) onDone();
  };
  const code = (id: string) => banks.find((b) => b.id === id)?.bank_code ?? id.slice(0, 8);
  if (open.length === 0 && !h.done) return <Empty text="Every bank already has an INR account." />;
  return (
    <form onSubmit={onSubmit} noValidate aria-label="Open an account" className="grid max-w-md gap-5">
      <SelectInput id="acct-bank" label="Bank" value={bankId} onChange={(v) => { setBankId(v); setLocal({}); h.clearProblem(); }} error={local.bank || h.serverErrors.bank}
        hint="An INR account opens at ₹0.00. Add liquidity to it afterwards.">
        <option value="">Choose a bank…</option>
        {open.map((b) => <option key={b.id} value={b.id}>{b.bank_code} · {b.name.replace("Simulated ", "")}</option>)}
        {presetBank !== "" && !open.some((b) => b.id === presetBank) && banks.some((b) => b.id === presetBank) && <option value={presetBank}>{code(presetBank)}</option>}
      </SelectInput>
      {h.problem && <ProblemBanner problem={h.problem} problemKey={h.problemKey} />}
      <div><button type="submit" disabled={h.busy} className={primaryBtn}>{h.busy ? "Opening…" : "Open INR account"}</button></div>
      {h.done && <ResultPanel replayed={false} idemKey={null} title={`INR account opened for ${code(h.done.body.bank_id)}`}><p>Balance {formatMinor(h.done.body.available_balance_minor)}.</p></ResultPanel>}
    </form>
  );
}

function LiquidityForm({ banks, accounts, onDone }: { banks: Bank[]; accounts: Account[]; onDone: () => void }) {
  const parts = accounts.filter((a) => a.kind === "PARTICIPANT");
  const code = (id: string) => banks.find((b) => b.id === id)?.bank_code ?? id.slice(0, 8);
  const [input, setInput] = useState({ accountId: "", direction: "TOP_UP", amount: "", reason: "" });
  const [local, setLocal] = useState<Errors>({});
  const h = useSubmit<{ ledger_transaction: { id: string }; account: Account }>(LIQUIDITY_FIELDS);
  const set = (k: keyof typeof input) => (v: string) => { setInput((o) => ({ ...o, [k]: v })); setLocal((e) => ({ ...e, [k]: "" })); h.clearProblem(); };
  const err = (k: string) => local[k] || h.serverErrors[k] || undefined;
  const amount = parseRupees(input.amount);
  const chosen = parts.find((a) => a.id === input.accountId);
  const onSubmit = async (e: FormEvent) => {
    e.preventDefault();
    const v = validateLiquidity(input);
    setLocal(v.errors);
    if (!v.body) return;
    const d = await h.submit(`/accounts/${input.accountId}/liquidity`, v.body, { idempotent: true });
    if (d) onDone();
  };
  const another = () => { h.reset(); setInput((o) => ({ ...o, amount: "", reason: "" })); setLocal({}); };
  if (parts.length === 0) return <Empty text="No participant account exists yet. Open an account for a bank first." />;
  return (
    <form onSubmit={onSubmit} noValidate aria-label="Top up or withdraw" className="grid gap-5">
      <div className="grid gap-4 md:grid-cols-2">
        <SelectInput id="liq-account" label="Account" value={input.accountId} onChange={set("accountId")} error={err("account")}
          hint={chosen ? `Available now: ${formatMinor(chosen.available_balance_minor)}` : undefined}>
          <option value="">Choose an account…</option>
          {parts.map((a) => <option key={a.id} value={a.id}>{code(a.bank_id)} · {formatMinor(a.available_balance_minor)}</option>)}
        </SelectInput>
        <SelectInput id="liq-direction" label="Direction" value={input.direction} onChange={set("direction")} error={err("direction")}>
          <option value="TOP_UP">Top up (from the simulated funding source)</option>
          <option value="WITHDRAW">Withdraw (back to the funding source)</option>
        </SelectInput>
        <TextInput id="liq-amount" label="Amount (₹)" value={input.amount} onChange={set("amount")} error={err("amount")} inputMode="decimal" placeholder="e.g. 50,000"
          hint={amount.ok ? <>Sent as <b className="tnum">{amount.minor}</b> paise ({formatMinor(amount.minor)}).</> : "Rupees with up to two decimals."} />
        <TextInput id="liq-reason" label="Reason" value={input.reason} onChange={set("reason")} error={err("reason")} maxLength={500} placeholder="e.g. opening liquidity" />
      </div>
      {h.problem && <ProblemBanner problem={h.problem} problemKey={h.problemKey} onRetry={() => void onSubmit({ preventDefault() {} } as FormEvent)} />}
      <div className="flex flex-wrap items-center gap-3">
        <button type="submit" disabled={h.busy} className={primaryBtn}>{h.busy ? "Posting…" : input.direction === "TOP_UP" ? "Top up" : "Withdraw"}</button>
        <span className="text-xs text-ink/45">One balanced ledger transaction. Safe to press twice.</span>
      </div>
      {h.done && (
        <ResultPanel replayed={h.done.replayed} idemKey={h.done.key} title="Ledger transaction written"
          actions={<button type="button" onClick={another} className={ghostBtn}>Start another</button>}>
          <p>{code(h.done.body.account.bank_id)} now has <b className="tnum">{formatMinor(h.done.body.account.available_balance_minor)}</b> available{h.done.replayed ? " (the account as it is now; the adjustment itself was made earlier)" : ""}.</p>
          {!h.done.replayed && <p className="mt-1 text-[12px] text-ink/55">Press the button again without changing anything to see a safe replay. Use Start another for a new adjustment.</p>}
        </ResultPanel>
      )}
    </form>
  );
}
