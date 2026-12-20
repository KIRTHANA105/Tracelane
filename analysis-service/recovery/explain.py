"""Why a recovery problem is INFEASIBLE, for a human operator (docs/phase7-plan.md, decision 4).

Three layers:
1. Static findings: exact checks that need no solver. Each one alone proves that a requirement
   cannot be met (a failed payment, a bank that is never ACTIVE in time, a deadline before the
   earliest slot, an amount the payer could not reach even if every payment to it settled first,
   a dependency cycle, too little capacity).
2. A conflict from the solver: the requirement, dependency and capacity groups it found sufficient
   for infeasibility, then shrunk by deleting one group at a time (each deletion checked by a
   bounded re-solve). minimal is true only if every remaining group was shown necessary.
3. Relaxations: for each group of the conflict, a re-solve without only that group says whether
   the problem would then be feasible. Checked, never guessed.

A conflict is one set of constraints that cannot all hold together; there may be others.
Liquidity, bank availability and slot rules are facts of the scenario and are never relaxed.
"""

from __future__ import annotations

from recovery import cpsat
from recovery.problem import Problem

# An explanation may use EXPLAIN_SHARE of the optimizer's deterministic budget: a quarter for the
# conflict, the rest split evenly over at most MAX_CHECKS feasibility checks (shrinking, then
# relaxations). A check that runs out of budget is reported as unknown, never guessed.
EXPLAIN_SHARE = 0.5
MAX_CHECKS = 30


def _ref(problem: Problem, pid: str) -> str:
    return problem.refs.get(pid, pid)


def _bank(problem: Problem, b: str) -> str:
    return problem.codes.get(b, b)


def funds_ceiling(problem: Problem, pid: str, by: int) -> int:
    """The most the payer of pid could hold before slot by ends: its opening balance plus every
    payment to it that could settle by then, as if they all settled first and it paid nothing."""
    item = problem.by_id[pid]
    total = problem.opening[item.payer]
    for other in problem.items:
        if other.id != pid and other.payee == item.payer and any(t <= by for t in problem.allowed_slots(other)):
            total += other.amount
    return total


def static_findings(problem: Problem) -> list[dict]:
    out: list[dict] = []

    def add(kind, message, payment_ids=(), bank_ids=(), **data):
        out.append({"kind": kind, "payment_ids": list(payment_ids), "bank_ids": list(bank_ids),
                    "message": message, "data": data})

    for r in problem.requirements:
        pid, by = r.payment_id, r.by
        if pid in problem.failed:
            add("REQUIRED_PAYMENT_FAILED", f"Payment {_ref(problem, pid)} is required, but the scenario fails it, so "
                f"it cannot settle.", [pid])
            continue
        if pid in problem.rejected:
            add("REQUIRED_PAYMENT_REJECTED", f"Payment {_ref(problem, pid)} is required, but it is rejected when it "
                f"arrives ({problem.rejected[pid]}).", [pid])
            continue
        item = problem.by_id[pid]
        if by < 0:
            add("REQUIRED_DEADLINE_ALREADY_PASSED", f"Payment {_ref(problem, pid)} must meet its deadline, but the "
                f"deadline had already passed when the snapshot was taken.", [pid], by_slot=by)
            continue
        if by < item.earliest:
            add("REQUIRED_BEFORE_EARLIEST_SLOT", f"Payment {_ref(problem, pid)} must settle by slot {by}, but it "
                f"cannot settle before slot {item.earliest} (arrival or delay).", [pid], by_slot=by,
                earliest_slot=item.earliest)
            continue
        if not [t for t in problem.allowed_slots(item) if t <= by]:
            banks = [b for b in (item.payer, item.payee)
                     if not any(problem.available(b, t) for t in range(item.earliest, by + 1))]
            names = " and ".join(_bank(problem, b) for b in banks) or "its banks"
            add("REQUIRED_BANK_UNAVAILABLE", f"Payment {_ref(problem, pid)} must settle by slot {by}, but {names} "
                f"{'is' if len(banks) == 1 else 'are'} not ACTIVE in any slot from {item.earliest} to {by}.",
                [pid], banks, by_slot=by)
            continue
        ceiling = funds_ceiling(problem, pid, by)
        if ceiling < item.amount:
            add("REQUIRED_EXCEEDS_REACHABLE_FUNDS",
                f"Payment {_ref(problem, pid)} needs {item.amount}, but its payer {_bank(problem, item.payer)} starts "
                f"with {problem.opening[item.payer]} and could hold at most {ceiling} by slot {by}, even if every "
                f"payment it could receive by then settled first.", [pid], [item.payer], amount_minor=item.amount,
                opening_minor=problem.opening[item.payer], reachable_minor=ceiling, by_slot=by)

    # Dependency cycles: none of their payments can ever settle.
    graph: dict[str, list[str]] = {}
    for p, r in problem.dependencies:
        graph.setdefault(p, []).append(r)
    required = {r.payment_id for r in problem.requirements}
    for cycle in _cycles(graph):
        if required & set(cycle):
            names = " -> ".join(_ref(problem, c) for c in (*cycle, cycle[0]))
            add("DEPENDENCY_CYCLE", f"These payments depend on each other in a cycle ({names}), so none of them can "
                f"settle, and at least one is required.", cycle)
    for p, r in problem.dependencies:
        if p in required and (r in problem.failed or r in problem.rejected):
            add("REQUIRED_DEPENDS_ON_IMPOSSIBLE", f"Payment {_ref(problem, p)} is required but depends on payment "
                f"{_ref(problem, r)}, which the scenario fails or rejects.", [p, r])

    # Capacity, counted: required payments due by slot t need at most capacity * (t + 1) places.
    if problem.capacity is not None:
        for t in range(problem.horizon):
            due = sorted(r.payment_id for r in problem.requirements if r.by <= t)
            if len(due) > problem.capacity * (t + 1):
                add("CAPACITY_TOO_SMALL", f"{len(due)} required payments must settle by slot {t}, but slots 0 to "
                    f"{t} hold at most {problem.capacity * (t + 1)} settlements.", due, slot=t,
                    capacity=problem.capacity)
                break
    return out


def _cycles(graph: dict[str, list[str]]) -> list[list[str]]:
    """Strongly connected groups with more than one payment (a payment cannot depend on itself)."""
    index, low, stack, on, out, counter = {}, {}, [], set(), [], [0]

    def visit(v: str) -> None:  # Tarjan; graphs here have at most 200 edges
        index[v] = low[v] = counter[0]
        counter[0] += 1
        stack.append(v)
        on.add(v)
        for w in sorted(graph.get(v, ())):
            if w not in index:
                visit(w)
                low[v] = min(low[v], low[w])
            elif w in on:
                low[v] = min(low[v], index[w])
        if low[v] == index[v]:
            group = []
            while True:
                w = stack.pop()
                on.discard(w)
                group.append(w)
                if w == v:
                    break
            if len(group) > 1:
                out.append(sorted(group))

    for v in sorted(graph):
        if v not in index:
            visit(v)
    return sorted(out)


def group_name(key: tuple) -> str:
    """Stable text form of a constraint group: req:<payment>, dep:<payment>:<depends_on>, cap."""
    return ":".join(key)


def describe(problem: Problem, key: tuple) -> dict:
    return {"group": group_name(key), **_describe(problem, key)}


def _describe(problem: Problem, key: tuple) -> dict:
    if key[0] == "req":
        r = problem.requirement(key[1])
        when = f"by slot {r.by}" if r.by < problem.horizon - 1 else "within the horizon"
        why = " and ".join({"EXPLICIT": "required in the recovery settings",
                            "HARD_DEADLINE": "hard deadline"}[s] for s in r.sources)
        return {"kind": "REQUIRED_PAYMENT", "payment_ids": [r.payment_id], "bank_ids": [],
                "message": f"Payment {_ref(problem, r.payment_id)} must settle {when} ({why}).",
                "data": {"by_slot": r.by, "sources": list(r.sources)}}
    if key[0] == "dep":
        return {"kind": "DEPENDENCY", "payment_ids": [key[1], key[2]], "bank_ids": [],
                "message": f"Payment {_ref(problem, key[1])} may settle only after payment {_ref(problem, key[2])}.",
                "data": {}}
    return {"kind": "SLOT_CAPACITY", "payment_ids": [], "bank_ids": [],
            "message": f"At most {problem.capacity} settlements per slot.", "data": {"capacity": problem.capacity}}


def explain(problem: Problem, det_budget: float, deadline: cpsat.Deadline) -> dict:
    total = det_budget * EXPLAIN_SHARE
    per_check = total * 0.75 / MAX_CHECKS
    findings = static_findings(problem)
    status, core, reproducible = cpsat.conflict(problem, total * 0.25, deadline)
    checks = 0

    def check(enabled: set) -> str | None:
        nonlocal checks, reproducible
        if checks >= MAX_CHECKS:
            return None
        checks += 1
        res, rep = cpsat.feasible(problem, enabled, per_check, deadline)
        reproducible = reproducible and rep
        return res

    minimal: bool | None = None
    if status == "INFEASIBLE":
        # Deletion-based shrinking, in the fixed key order: drop a group if the rest is still infeasible.
        kept, proven = list(core), True
        for key in list(core):
            res = check(set(k for k in kept if k != key))
            if res == "INFEASIBLE":
                kept = [k for k in kept if k != key]
            elif res != "FEASIBLE":  # out of checks or budget: this group was not shown necessary
                proven = False
        core, minimal = kept, proven
    relaxations = []
    all_keys = set(cpsat.constraint_keys(problem))
    for key in core:
        res = check(all_keys - {key})
        relaxations.append({**describe(problem, key),
                            "feasible_without_it": {"FEASIBLE": True, "INFEASIBLE": False}.get(res)})
    if findings:
        summary = findings[0]["message"]
    elif core:
        summary = ("These constraints cannot all hold together: " +
                   " ".join(describe(problem, k)["message"] for k in core))
    else:
        summary = "The solver proved that no schedule meets every requirement, but could not isolate a conflict."
    return {"summary": summary, "static_findings": findings,
            "conflict": [describe(problem, k) for k in core], "conflict_minimal": minimal,
            "conflict_status": status, "relaxations": relaxations, "reproducible": reproducible,
            "note": "A conflict is one set of constraints that cannot all hold together; there may be others. "
                    "Liquidity, bank availability and slots are facts of the scenario and are never relaxed. "
                    "feasible_without_it is null when the check ran out of budget."}
