# Phase 5 (Graph analysis): summary

All data is simulated. Endpoints: [api.md](api.md#graph-analysis). Decisions: [assumptions.md](assumptions.md).
Service internals: [analysis-service/README.md](../analysis-service/README.md).

**Built:**
- a stateless Python service (FastAPI, NetworkX) that turns a snapshot of the payment network into a directed
  graph: banks are nodes, every payment is its own edge payer → payee, weighted by amount;
- BFS and DFS reachability, upstream and downstream analysis, cycle detection, bank exposure summaries;
- three Go endpoints: `GET /analysis/network`, `GET /analysis/affected-payments`,
  `GET /analysis/banks/{id}/exposure`.

Every graph finding is labelled `POTENTIAL_EXPOSURE`. Reachability shows where a delay *could* spread. It never
proves that one payment depends on another.

## How a request flows
1. Go validates the parameters, opens one `REPEATABLE READ, READ ONLY` transaction, checks that the payment or
   bank exists, reads banks, balances and payments, and ends the transaction.
2. Go POSTs that snapshot to the service (10 s timeout) **without holding a database connection**.
3. The service validates the snapshot, builds the graph and answers. Go checks that the answer is a JSON object
   with a disclaimer and passes it through unchanged.

Why this design:
- **Go sends the data; Python has no database access.** The service is a pure function of its input: easy to test,
  no second set of credentials, no duplicated SQL. Phase 6 can store and replay the same snapshot.
- **REPEATABLE READ** gives every query the same instant. With READ COMMITTED, a settlement between the balance
  query and the payment query would show money that moved for a payment still marked QUEUED.
- **READ ONLY** makes PostgreSQL itself refuse a write, whatever the code does.
- **Not part of `/ready`.** Only these three endpoints need the service; payments and settlement work without it.

## Invariants and the tests that prove them

| # | Invariant | Proven by |
|---|---|---|
| A1 | Same snapshot → identical bytes, also with the input lists shuffled | `test_same_input_gives_identical_bytes` (200 networks); Go: two calls differ only in `snapshot.as_of` |
| A2 | Input never modified; the database never written | `test_request_body_is_not_modified`, `test_analysis_functions_do_not_modify_the_snapshot`; Go: `TestSnapshotTxRejectsWrites` (SQLSTATE 25006), `TestAnalysisNeverWrites` (fingerprint of every table) |
| A3 | BFS = DFS = NetworkX = an independent Warshall closure | `test_reachability_matches_independent_closure` (500 random graphs, both directions) |
| A4 | Hop counts are shortest paths | `test_bfs_hops_are_shortest_paths` (Floyd–Warshall) |
| A5 | Cycle detection = brute force | `test_cycles_match_brute_force_on_random_graphs` (300 graphs, also per bank) |
| A6 | Only open payments carry exposure | `test_closed_payment_breaks_the_chain`, `test_no_closed_payment_is_ever_reported` |
| A7 | Every finding is labelled; nothing without a disclaimer leaves the API | `test_every_finding_is_labelled_potential_exposure`; Go: `TestAnalysisWithRealService`, `TestAnalysisServiceFailures/no_disclaimer` |
| A8 | Money is exact integers; int64 overflow is an error | `test_money_is_integer_and_totals_are_exact`, `test_totals_that_overflow_int64_are_an_explicit_error` |
| A9 | Parallel payments are all kept | `test_parallel_payments_are_all_kept`, `test_no_payment_is_lost_in_aggregation` |
| A10 | Invalid snapshots are rejected with the field path | `test_invalid_snapshot_rejected` (22 cases × 3 endpoints) |
| A11 | Work is bounded | `test_cycle_count_is_bounded`, `test_cycle_length_is_bounded`, `test_search_through_one_bank_is_bounded`; Go: `TestSnapshotLimits` |
| A12 | The snapshot is one instant, over the whole network | `TestSnapshotIsConsistentWhileBatchesSettle` (below), `TestSnapshotIgnoresLaterCommits` |
| A13 | A broken service never hangs the API or leaks details | `TestAnalysisServiceFailures` (14 cases × 3 endpoints), `TestAnalysisReleasesItsConnectionBeforeTheCall` |
| A14 | Hand-checked networks | `tests/test_golden.py`; Go: `TestAnalysisWithRealService` |

**A12 in detail.** While two batches settle 80 payments and liquidity is topped up, the test keeps taking
whole-network snapshots and reads the ledger in the same transaction. In every snapshot: the sum of all
participant balances = the ledger total = the negative of the funding source's balance; each bank's balance = its
ledger entries; and each bank's balance = its non-settlement money + received − sent over the payments the
snapshot shows as SETTLED. The per-bank checks matter: a settlement moves money between two participants, so the
sum alone cannot reveal a torn read.

**Safeguards removed and shown to fail:**
- Python: closed payments traversed → 13 tests fail; label removed → the labelling test fails.
- Go: `READ ONLY` removed → writes succeed inside the snapshot transaction; `REPEATABLE READ` removed → both A12
  tests fail; the 5xx → 503 mapping removed → `TestAnalysisServiceFailures` fails; the disclaimer check removed →
  an unlabelled answer gets through and the test fails.

## A bug found while building the Go side
`find_cycles(through=bank)` listed every cycle of the bank's group and kept those containing the bank. For a bank
next to a dense cluster that is not bounded: 15 banks ran for over 60 s without an answer. The search now starts at the bank,
only follows paths that can still return within 10 banks, and stops after 200,000 steps with `truncated: true`.

## Measured size
The service alone, in the test client, synthetic networks (short ids):

| Banks | Payments | network | affected | exposure |
|---|---|---|---|---|
| 56 | 1,000 | 0.2 s | 0.1 s | 0.1 s |
| 500 | 5,000 | 0.4 s | 0.1 s | 0.3 s |
| 56 | 20,000 | 0.7 s | 0.5 s | 0.8 s |
| 5,000 | 20,000 | **11.7 s** | 0.8 s | 0.8 s |

At the very top of the limits the network view exceeds the 10 s timeout and the client gets an explicit 503. See
[known-issues.md](known-issues.md).

## How to run
- Python tests: `docker build --target test -t clearset-analysis:test analysis-service && docker run --rm clearset-analysis:test`
- Go tests: `go test ./...` with `TEST_DATABASE_URL`. `TestAnalysisWithRealService` is skipped unless
  `ANALYSIS_TEST_URL` is set (README, "Tests").
- `scripts/endpoints-phase5.sh BASE_URL TAG`

## Not in Phase 5
- the visual network page (Phase 8), scenario simulation (Phase 6), recovery strategies (Phase 7);
- timing or liquidity in the traversal: the liquidity figures are indicators and never filter findings.
