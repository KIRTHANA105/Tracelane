"""Phase 7: recovery strategies compared on one problem (SIMULATED data only).

problem    the recovery problem built once from a scenario (snapshot, disruptions, recovery config)
checker    independent replay of a schedule against the hard constraints and the requirements
objective  the documented weighted objective, evaluated on any schedule
metrics    the comparison metrics, computed from a replayed schedule
heuristics FIFO, PRIORITY and FEASIBLE_FIRST through the Phase 6 engine
cpsat      the OR-Tools CP-SAT model
explain    why a problem is infeasible, in words an operator can act on
compare    runs all four strategies and builds the comparison
"""
