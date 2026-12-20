"""The CP-SAT model (Google OR-Tools). Documented in docs/phase7-plan.md, decision 1.

Variables (payments sorted by id, so the model is built in the same order every time):
  at[i,t]   payment i settles in slot t; created only for slots where it is allowed (not before its
            earliest slot, payer and payee ACTIVE). x[i] = sum_t at[i,t] (settled or not).
  b[i,j]    for interacting pairs i < j: i settles before j. A pair interacts when one payment's
            payer is a bank of the other, or a dependency links them; the order of other pairs
            changes no constraint and no cost.
  pos[i]    a position; b[i,j] => pos[i] < pos[j] among settled payments, which keeps the order
            free of cycles inside a slot.
  y[q,p]    q settled and before p (q touches p's payer).
  peak[b], units[b]   the bank's peak net debit, and ceil(peak / unit).

Hard constraints:
  liquidity   x[p] => opening[payer] + sum_q y[q,p] * (q's effect on the payer) >= amount[p]
  bank, earliest   by the slots at[i,t] exists for
  order       slots never decrease along b (b[i,j] => slot_i <= slot_j when both settle)
  dependency  x[p] => x[r] and r before p                     (one constraint group per dependency)
  capacity    sum_i at[i,t] <= slot_capacity for every t        (one group)
  requirement sum_{t <= by} at[p,t] = 1                         (one group per required payment)

Soft (the objective, see recovery/objective.py): delay, priority-weighted lateness, liquidity
units, unsettled penalties.

Determinism: one worker, a fixed seed, a deterministic-time budget; the wall-clock limit is only a
safety ceiling, and a result cut by it is marked reproducible: false.
"""

from __future__ import annotations

import time
from dataclasses import dataclass, field

import ortools
from ortools.sat.python import cp_model

from recovery.objective import settled_cost, unsettled_cost
from recovery.problem import Problem

ORTOOLS_VERSION = ortools.__version__

# Constraint groups that can be switched off or guarded; liquidity, banks and slots never are.
Key = tuple  # ("req", payment_id) | ("dep", payment_id, depends_on) | ("cap",)


def constraint_keys(problem: Problem) -> list[Key]:
    keys: list[Key] = [("req", r.payment_id) for r in problem.requirements]
    keys += [("dep", p, r) for p, r in problem.dependencies]
    if problem.capacity is not None:
        keys.append(("cap",))
    return keys


@dataclass
class Built:
    model: cp_model.CpModel
    at: dict
    x: list
    pos: list
    guards: dict = field(default_factory=dict)  # Key -> assumption literal (guarded models only)


def build(problem: Problem, enabled: set | None = None, guarded: bool = False, objective: bool = True) -> Built:
    """enabled: the constraint groups to post (None = all). guarded: post them behind assumption
    literals instead, so the solver can say which of them conflict."""
    m = cp_model.CpModel()
    items = problem.items
    idx = {it.id: i for i, it in enumerate(items)}
    N = len(items)
    keys = constraint_keys(problem)
    on = set(keys) if enabled is None else set(enabled)

    at: dict[tuple[int, int], cp_model.IntVar] = {}
    slots_of: list[list[int]] = []
    x = []
    for i, it in enumerate(items):
        lits = []
        slots_of.append(problem.allowed_slots(it))
        for t in slots_of[i]:
            v = m.new_bool_var(f"at_{i}_{t}")
            at[i, t] = v
            lits.append(v)
        xi = m.new_bool_var(f"x_{i}")
        if lits:
            m.add(sum(lits) == xi)
        else:
            m.add(xi == 0)  # no slot where it could settle
        x.append(xi)
    can = [bool(s) for s in slots_of]
    slot_expr = [sum(t * at[i, t] for t in slots_of[i]) for i in range(N)]

    # Interacting pairs (both payments must have at least one allowed slot).
    pairs: set[tuple[int, int]] = set()
    for i in range(N):
        a = items[i]
        for j in range(i + 1, N):
            c = items[j]
            if can[i] and can[j] and (a.payer in (c.payer, c.payee) or c.payer in (a.payer, a.payee)):
                pairs.add((i, j))
    for p, r in problem.dependencies:
        if p in idx and r in idx and can[idx[p]] and can[idx[r]]:
            pairs.add((min(idx[p], idx[r]), max(idx[p], idx[r])))

    pos = [m.new_int_var(0, max(N - 1, 0), f"pos_{i}") for i in range(N)]
    for i in range(N):
        m.add(pos[i] == 0).only_enforce_if(x[i].Not())
    order: dict[tuple[int, int], cp_model.IntVar] = {}
    for i, j in sorted(pairs):
        b = m.new_bool_var(f"b_{i}_{j}")
        order[i, j] = b
        both = [x[i], x[j]]
        m.add(slot_expr[i] <= slot_expr[j]).only_enforce_if([*both, b])
        m.add(slot_expr[j] <= slot_expr[i]).only_enforce_if([*both, b.Not()])
        m.add(pos[i] + 1 <= pos[j]).only_enforce_if([*both, b])
        m.add(pos[j] + 1 <= pos[i]).only_enforce_if([*both, b.Not()])
        m.add(b == 0).only_enforce_if(x[i].Not())  # no meaningless choices for unsettled payments
        m.add(b == 0).only_enforce_if(x[j].Not())

    def before(q: int, p: int):
        """Literal: q is before p (meaningful when both settle)."""
        return order[q, p] if q < p else order[p, q].Not()

    # Liquidity and peaks.
    unit = problem.liquidity_unit
    peak, units = {}, {}
    for b in sorted({it.payer for it in items}):
        cap = problem.opening[b]
        peak[b] = m.new_int_var(0, cap, f"peak_{b}")
        units[b] = m.new_int_var(0, -(-cap // unit), f"units_{b}")
        m.add(units[b] * unit >= peak[b])
    for p, it in enumerate(items):
        if not can[p]:
            continue
        bank = it.payer
        effect = []
        for q, other in enumerate(items):
            if q == p or not can[q] or bank not in (other.payer, other.payee):
                continue
            y = m.new_bool_var(f"y_{q}_{p}")
            lit = before(q, p)
            m.add_bool_and([x[q], lit]).only_enforce_if(y)
            m.add_bool_or([x[q].Not(), lit.Not()]).only_enforce_if(y.Not())
            effect.append((other.amount if other.payee == bank else -other.amount) * y)
        if not effect:  # no other payment moves the payer's money: only its opening balance counts
            if problem.opening[bank] < it.amount:
                m.add(x[p] == 0)
            m.add(peak[bank] >= it.amount).only_enforce_if(x[p])
            continue
        net_in = sum(effect)
        m.add(problem.opening[bank] + net_in >= it.amount).only_enforce_if(x[p])
        m.add(peak[bank] + net_in >= it.amount).only_enforce_if(x[p])

    # Switchable groups.
    def post(key: Key, constraints) -> None:
        if key not in on:
            return
        if guarded:
            g = m.new_bool_var(f"guard_{len(_guards)}")
            _guards[key] = g
            for ct in constraints:
                ct.only_enforce_if(g)
        # unguarded: the constraints are already posted

    _guards: dict[Key, cp_model.IntVar] = {}
    false = m.new_bool_var("false")
    m.add(false == 0)
    for r in problem.requirements:
        key = ("req", r.payment_id)
        if key not in on:
            continue
        if r.payment_id not in idx:
            post(key, [m.add_bool_or([false])])  # failed or rejected: cannot settle at all
            continue
        i = idx[r.payment_id]
        lits = [at[i, t] for t in slots_of[i] if t <= r.by]
        post(key, [m.add(sum(lits) == 1) if lits else m.add_bool_or([false])])
    for p, r in problem.dependencies:
        key = ("dep", p, r)
        if key not in on or p not in idx:
            continue
        if r not in idx:
            post(key, [m.add(x[idx[p]] == 0)])  # depends on a payment that cannot settle
            continue
        if not can[idx[r]] or not can[idx[p]]:
            post(key, [m.add(x[idx[p]] == 0)])
            continue
        post(key, [m.add_implication(x[idx[p]], x[idx[r]]),
                   m.add_bool_or([x[idx[p]].Not(), before(idx[r], idx[p])])])
    if problem.capacity is not None and ("cap",) in on:
        cts = []
        for t in range(problem.horizon):
            lits = [v for (j, s), v in at.items() if s == t]
            if lits:
                cts.append(m.add(sum(lits) <= problem.capacity))
        post(("cap",), cts)
    if guarded:
        m.add_assumptions([_guards[k] for k in keys if k in _guards])

    if objective:
        const, terms = 0, []
        for i, it in enumerate(items):
            u = unsettled_cost(problem, it)
            const += u
            terms.append(-u * x[i])
            for t in slots_of[i]:
                d, lt = settled_cost(problem, it, t)
                if d + lt:
                    terms.append((d + lt) * at[i, t])
        w_liq = problem.weights["liquidity"]
        if w_liq:
            terms += [w_liq * units[b] for b in units]
        m.minimize(sum(terms) + const)
    return Built(m, at, x, pos, _guards)


@dataclass
class Solved:
    status: str  # OPTIMAL | FEASIBLE | INFEASIBLE | NO_SOLUTION_FOUND
    schedule: list[tuple[str, int]] | None
    objective: int | None
    bound: int | None
    stats: dict
    reproducible: bool
    wall_ms: int


_STATUS = {cp_model.OPTIMAL: "OPTIMAL", cp_model.FEASIBLE: "FEASIBLE", cp_model.INFEASIBLE: "INFEASIBLE",
           cp_model.UNKNOWN: "NO_SOLUTION_FOUND"}


class Deadline:
    """One wall-clock deadline shared by every solve of a request (the main solve and the
    explanation's checks). It is a safety ceiling: normal solves end on their deterministic budget."""

    def __init__(self, seconds: float):
        self.at = time.monotonic() + seconds

    def remaining(self) -> float:
        return self.at - time.monotonic()


def solver_for(problem: Problem, det_budget: float, wall_seconds: float) -> cp_model.CpSolver:
    s = cp_model.CpSolver()
    s.parameters.num_workers = 1
    s.parameters.random_seed = problem.seed % (2**31 - 1)
    s.parameters.max_deterministic_time = float(det_budget)
    s.parameters.max_time_in_seconds = float(wall_seconds)
    s.parameters.log_search_progress = False
    return s


@dataclass
class Run:
    solver: cp_model.CpSolver | None
    status: str
    reproducible: bool
    stats: dict
    wall_ms: int


def _run(problem: Problem, built: Built, det_budget: float, deadline: Deadline) -> Run:
    left = deadline.remaining()
    if left <= 0.01:
        # The shared ceiling is spent: not solved at all, and what is reported depends on timing.
        return Run(None, "NO_SOLUTION_FOUND", False, {"deterministic_time_milli": 0, "conflicts": 0,
                                                       "branches": 0}, 0)
    solver = solver_for(problem, det_budget, left)
    t0 = time.perf_counter()
    code = solver.solve(built.model)
    wall_ms = int((time.perf_counter() - t0) * 1000)
    if code == cp_model.MODEL_INVALID:
        raise RuntimeError("CP-SAT model invalid: " + built.model.validate())
    status = _STATUS[code]
    det = solver.response_proto.deterministic_time
    # A solve that stops before proving its answer stopped on a limit. If the deterministic budget
    # was not used up, the wall-clock ceiling stopped it: that answer depends on machine speed.
    reproducible = status in ("OPTIMAL", "INFEASIBLE") or det >= det_budget
    stats = {"deterministic_time_milli": int(round(det * 1000)), "conflicts": int(solver.num_conflicts),
             "branches": int(solver.num_branches)}
    return Run(solver, status, reproducible, stats, wall_ms)


def solve(problem: Problem, det_budget: float, deadline: Deadline) -> Solved:
    built = build(problem)
    r = _run(problem, built, det_budget, deadline)
    if r.status not in ("OPTIMAL", "FEASIBLE"):
        return Solved(r.status, None, None, None, r.stats, r.reproducible, r.wall_ms)
    solver, items = r.solver, problem.items
    settled = []
    for (i, t), v in built.at.items():
        if solver.boolean_value(v):
            settled.append((t, solver.value(built.pos[i]), items[i].id))
    settled.sort()
    schedule = [(pid, t) for t, _, pid in settled]
    objective = int(round(solver.objective_value))
    # The bound is a float; the objective is an integer, so its ceiling is still a valid lower bound.
    bound = int(-(-(solver.best_objective_bound - 1e-6) // 1))
    return Solved(r.status, schedule, objective, bound, r.stats, r.reproducible, r.wall_ms)


def feasible(problem: Problem, enabled: set, det_budget: float, deadline: Deadline) -> tuple[str, bool]:
    """Satisfiability only (no objective) with these constraint groups: (FEASIBLE, INFEASIBLE or
    NO_SOLUTION_FOUND, reproducible). Used to shrink a conflict and to verify relaxations."""
    built = build(problem, enabled=enabled, objective=False)
    r = _run(problem, built, det_budget, deadline)
    return ("FEASIBLE" if r.status in ("OPTIMAL", "FEASIBLE") else r.status), r.reproducible


def conflict(problem: Problem, det_budget: float, deadline: Deadline) -> tuple[str, list[Key], bool]:
    """Solve with every group behind an assumption; on INFEASIBLE return the groups the solver
    found sufficient for infeasibility (a subset of the keys, not necessarily minimal)."""
    built = build(problem, guarded=True, objective=False)
    r = _run(problem, built, det_budget, deadline)
    if r.status != "INFEASIBLE":
        return r.status, [], r.reproducible
    by_index = {g.index: k for k, g in built.guards.items()}
    core = [by_index[i] for i in r.solver.sufficient_assumptions_for_infeasibility() if i in by_index]
    keys = constraint_keys(problem)
    return r.status, sorted(core, key=keys.index), r.reproducible
