package tests

// Phase 3 step 5a: batches. L12 (one open batch per payment), L14 (batch status
// rules), the multi-pass run, and L15 (deterministic runs).

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func (c *apiClient) createBatch(strategy string, ids []string) response {
	c.t.Helper()
	body := map[string]any{"strategy": strategy}
	if ids != nil {
		body["payment_ids"] = ids
	}
	return c.do("POST", "/api/v1/clearing/batches", body, nil)
}

func memberIDs(r response) []string {
	var out []string
	for _, m := range r.Body["members"].([]any) {
		out = append(out, m.(map[string]any)["payment_id"].(string))
	}
	slices.Sort(out)
	return out
}

// sendConcurrently fires the same request n times at once.
func (c *apiClient) sendConcurrently(n int, method, path string, body func(i int) any) []response {
	out := make([]response, n)
	errs := make([]error, n)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			<-start
			out[i], errs[i] = c.send(method, path, body(i), nil)
		})
	}
	close(start)
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			c.t.Fatal(err)
		}
	}
	return out
}

// eligibleNow lists QUEUED/DELAYED payments outside any open batch, sorted.
func eligibleNow(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT p.id::text FROM payments p WHERE p.status IN ('QUEUED', 'DELAYED')
		AND NOT EXISTS (SELECT 1 FROM batch_payments bp JOIN settlement_batches b ON b.id = bp.batch_id
		                 WHERE bp.payment_id = p.id AND b.status IN ('CREATED', 'CALCULATED', 'RUNNING'))
		ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

func assertNoPaymentInTwoOpenBatches(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if n := countRows(t, pool, `SELECT count(*) FROM (SELECT bp.payment_id FROM batch_payments bp
		JOIN settlement_batches b ON b.id = bp.batch_id WHERE b.status IN ('CREATED', 'CALCULATED', 'RUNNING')
		GROUP BY bp.payment_id HAVING count(*) > 1) x`); n != 0 {
		t.Fatalf("L12 violated: %d payments are in more than one open batch", n)
	}
}

func payments(t *testing.T, pool *pgxpool.Pool, n int) []string {
	t.Helper()
	payer, _ := simBank(t, pool, 0)
	payee, _ := simBank(t, pool, 0)
	ids := make([]string, n)
	for i := range ids {
		ids[i] = queuedPayment(t, pool, payer, payee, int64(100+i))
	}
	return ids
}

func TestBatchL12OneOpenBatchPerPayment(t *testing.T) {
	c := newAPI(t)
	pool := c.pool

	t.Run("disjoint explicit lists at once: both created", func(t *testing.T) {
		ids := payments(t, pool, 40)
		rs := c.sendConcurrently(2, "POST", "/api/v1/clearing/batches", func(i int) any {
			return map[string]any{"strategy": "FIFO", "payment_ids": ids[i*20 : (i+1)*20]}
		})
		for _, r := range rs {
			c.mustStatus(r, 201)
		}
		assertNoPaymentInTwoOpenBatches(t, pool)
	})

	t.Run("overlapping explicit lists at once: one 201, one 409, no shared payment", func(t *testing.T) {
		for round := range 5 {
			ids := payments(t, pool, 40)
			rs := c.sendConcurrently(2, "POST", "/api/v1/clearing/batches", func(i int) any {
				if i == 0 {
					return map[string]any{"strategy": "FIFO", "payment_ids": ids[:30]}
				}
				return map[string]any{"strategy": "FIFO", "payment_ids": ids[10:]}
			})
			var created, conflicts int
			for _, r := range rs {
				switch {
				case r.Status == 201:
					created++
				case r.Status == 409 && r.errCode() == "payment_in_open_batch":
					conflicts++
				default:
					t.Fatalf("round %d: unexpected %d %s", round, r.Status, r.Raw)
				}
			}
			if created != 1 || conflicts != 1 {
				t.Fatalf("round %d: %d created, %d conflicts; want 1 and 1", round, created, conflicts)
			}
			assertNoPaymentInTwoOpenBatches(t, pool)
		}
	})

	t.Run("two default creations at once: no shared payment, together every eligible payment", func(t *testing.T) {
		for round := range 5 {
			payments(t, pool, 30)
			eligible := eligibleNow(t, pool)
			if len(eligible) > 1000 {
				t.Fatalf("%d eligible payments exceed the 1000 batch limit; reset the test database", len(eligible))
			}
			rs := c.sendConcurrently(2, "POST", "/api/v1/clearing/batches", func(int) any {
				return map[string]any{"strategy": "PRIORITY"}
			})
			var union []string
			seen := map[string]int{}
			var statuses []int
			for _, r := range rs {
				statuses = append(statuses, r.Status)
				switch {
				case r.Status == 201:
					for _, id := range memberIDs(r) {
						seen[id]++
						union = append(union, id)
					}
				case r.Status == 422 && r.errCode() == "no_eligible_payments":
				default:
					t.Fatalf("round %d: unexpected %d %s", round, r.Status, r.Raw)
				}
			}
			for id, n := range seen {
				if n > 1 {
					t.Fatalf("round %d: payment %s is in both batches", round, id)
				}
			}
			slices.Sort(union)
			if !slices.Equal(union, eligible) {
				t.Fatalf("round %d: batches hold %d payments, %d were eligible", round, len(union), len(eligible))
			}
			if round == 0 {
				t.Logf("eligible before: %d; responses: %v; payments in batches: %d, shared: 0", len(eligible), statuses, len(union))
			}
			assertNoPaymentInTwoOpenBatches(t, pool)
		}
	})

	t.Run("payments not eligible or unknown are refused", func(t *testing.T) {
		ids := payments(t, pool, 2)
		c.mustStatus(c.do("POST", "/api/v1/payments/"+ids[0]+"/actions", map[string]any{"action": "HOLD", "reason": "simulated"}, nil), 200)
		if r := c.createBatch("FIFO", ids); r.Status != 409 || r.errCode() != "payment_not_eligible" {
			t.Fatalf("held payment: %d %s", r.Status, r.Raw)
		}
		if r := c.createBatch("FIFO", []string{"00000000-0000-4000-8000-000000000000"}); r.Status != 422 || r.errCode() != "payment_not_found" {
			t.Fatalf("unknown payment: %d %s", r.Status, r.Raw)
		}
		c.mustStatus(c.createBatch("FIFO", ids[1:]), 201)
		if r := c.createBatch("FIFO", ids[1:]); r.Status != 409 || r.errCode() != "payment_in_open_batch" {
			t.Fatalf("second batch: %d %s", r.Status, r.Raw)
		}
	})
}

func TestBatchL14StatusRules(t *testing.T) {
	c := newAPI(t)
	pool := c.pool
	ctx := context.Background()

	t.Run("strategies", func(t *testing.T) {
		ids := payments(t, pool, 1)
		for _, s := range []string{"FEASIBLE_FIRST", "CP_SAT"} {
			r := c.createBatch(s, ids)
			if r.Status != 422 || r.errCode() != "strategy_not_available" {
				t.Fatalf("%s: %d %s", s, r.Status, r.Raw)
			}
		}
		if r := c.createBatch("RANDOM", ids); r.Status != 400 || !slices.Contains(r.fieldErrors(), "strategy") {
			t.Fatalf("RANDOM: %d %s", r.Status, r.Raw)
		}
		if n := countRows(t, pool, `SELECT count(*) FROM batch_payments WHERE payment_id = $1`, ids[0]); n != 0 {
			t.Fatal("a refused creation stored members")
		}
	})

	t.Run("CREATED -> CALCULATED -> RUNNING -> COMPLETED, every other order 409", func(t *testing.T) {
		payer, _ := simBank(t, pool, 1_000)
		payee, _ := simBank(t, pool, 0)
		pid := queuedPayment(t, pool, payer, payee, 400)
		b := c.mustStatus(c.createBatch("FIFO", []string{pid}), 201)
		id := b.str("id")
		if b.str("status") != "CREATED" || b.Body["clearing"] != nil || b.Body["schedule"] != nil {
			t.Fatalf("created batch: %s", b.Raw)
		}
		expect409 := func(method, path string) {
			t.Helper()
			r := c.do(method, path, nil, nil)
			if r.Status != 409 || r.errCode() != "batch_status_conflict" {
				t.Fatalf("%s %s: %d %s", method, path, r.Status, r.Raw)
			}
		}
		expect409("POST", "/api/v1/settlement/batches/"+id+"/run") // before calculate
		res := c.mustStatus(c.do("GET", "/api/v1/settlement/batches/"+id+"/results", nil, nil), 200)
		if res.Body["summary"].(map[string]any)["not_attempted_count"] != float64(1) {
			t.Fatalf("results before run: %s", res.Raw)
		}
		calc := c.mustStatus(c.do("POST", "/api/v1/clearing/batches/"+id+"/calculate", nil, nil), 200)
		if calc.str("status") != "CALCULATED" || calc.Body["clearing"] == nil || len(calc.Body["schedule"].([]any)) != 1 {
			t.Fatalf("calculated batch: %s", calc.Raw)
		}
		expect409("POST", "/api/v1/clearing/batches/"+id+"/calculate") // twice
		started := c.mustStatus(c.do("POST", "/api/v1/settlement/batches/"+id+"/run", nil, nil), 202)
		if started.str("status") != "RUNNING" || started.Header.Get("Location") != "/api/v1/clearing/batches/"+id {
			t.Fatalf("run accepted: %s (Location %q)", started.Raw, started.Header.Get("Location"))
		}
		if st := c.waitForBatch(id); st != "COMPLETED" {
			t.Fatalf("run ended %s", st)
		}
		expect409("POST", "/api/v1/settlement/batches/"+id+"/run")     // after completion
		expect409("POST", "/api/v1/clearing/batches/"+id+"/calculate") // after completion
	})

	t.Run("two runs at once: exactly one starts (202), the other gets 409", func(t *testing.T) {
		for round := range 3 {
			payer, _ := simBank(t, pool, 1_000_000)
			payee, _ := simBank(t, pool, 0)
			var ids []string
			for range 25 {
				ids = append(ids, queuedPayment(t, pool, payer, payee, 1_000))
			}
			id := c.mustStatus(c.createBatch("FIFO", ids), 201).str("id")
			c.mustStatus(c.do("POST", "/api/v1/clearing/batches/"+id+"/calculate", nil, nil), 200)
			rs := c.sendConcurrently(2, "POST", "/api/v1/settlement/batches/"+id+"/run", func(int) any { return nil })
			codes := []int{rs[0].Status, rs[1].Status}
			slices.Sort(codes)
			if !slices.Equal(codes, []int{202, 409}) {
				t.Fatalf("round %d: statuses %v, want one 202 and one 409: %s | %s", round, codes, rs[0].Raw, rs[1].Raw)
			}
			if st := c.waitForBatch(id); st != "COMPLETED" {
				t.Fatalf("round %d: run ended %s", round, st)
			}
			// Each payment attempted exactly once: the second run did nothing.
			if n := countRows(t, pool, `SELECT count(*) FROM settlement_attempts WHERE batch_id = $1`, id); n != 25 {
				t.Fatalf("round %d: %d attempts, want 25", round, n)
			}
			if round == 0 {
				for _, r := range rs {
					if r.Status == 409 {
						t.Logf("second run: 409 %s", r.Raw)
					}
				}
			}
		}
		assertLedgerConsistent(t, pool)
	})

	t.Run("database enforces the batch status graph and fixed membership", func(t *testing.T) {
		payer, _ := simBank(t, pool, 1_000)
		payee, _ := simBank(t, pool, 0)
		pid := queuedPayment(t, pool, payer, payee, 100)
		id := c.mustStatus(c.createBatch("FIFO", []string{pid}), 201).str("id")
		expectConstraint(t, pool, "settlement_batches_status_transition", func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE settlement_batches SET status = 'RUNNING', started_at = now() WHERE id = $1`, id)
			return err
		})
		c.mustStatus(c.do("POST", "/api/v1/clearing/batches/"+id+"/calculate", nil, nil), 200)
		other := payments(t, pool, 1)
		expectConstraint(t, pool, "batch_payments_batch_open_for_members", func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `INSERT INTO batch_payments (batch_id, payment_id) VALUES ($1, $2)`, id, other[0])
			return err
		})
		expectConstraint(t, pool, "settlement_batches_immutable_fields", func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE settlement_batches SET schedule = '[]', status = 'RUNNING', started_at = now() WHERE id = $1`, id)
			return err
		})
		c.runBatch(id)
		expectConstraint(t, pool, "settlement_batches_status_transition", func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE settlement_batches SET status = 'RUNNING', completed_at = NULL WHERE id = $1`, id)
			return err
		})
		expectAppendOnly(t, pool, `DELETE FROM batch_payments WHERE batch_id = '`+id+`'`)
		expectAppendOnly(t, pool, `UPDATE settlement_attempts SET result = 'SETTLED' WHERE batch_id = '`+id+`'`)
	})

	t.Run("unknown batch and bad input", func(t *testing.T) {
		if r := c.do("GET", "/api/v1/clearing/batches/00000000-0000-4000-8000-000000000000", nil, nil); r.Status != 404 || r.errCode() != "batch_not_found" {
			t.Fatalf("%d %s", r.Status, r.Raw)
		}
		if r := c.do("POST", "/api/v1/settlement/batches/00000000-0000-4000-8000-000000000000/run", nil, nil); r.Status != 404 {
			t.Fatalf("%d %s", r.Status, r.Raw)
		}
		ids := payments(t, pool, 2)
		ref := "SIM-REF-" + uniqueBankCode()
		c.mustStatus(c.do("POST", "/api/v1/clearing/batches", map[string]any{"strategy": "FIFO", "batch_ref": ref, "payment_ids": ids[:1]}, nil), 201)
		if r := c.do("POST", "/api/v1/clearing/batches", map[string]any{"strategy": "FIFO", "batch_ref": ref, "payment_ids": ids[1:]}, nil); r.Status != 409 || r.errCode() != "batch_ref_taken" {
			t.Fatalf("duplicate ref: %d %s", r.Status, r.Raw)
		}
		if r := c.do("POST", "/api/v1/clearing/batches", map[string]any{"strategy": "FIFO", "payment_ids": []string{ids[1], ids[1]}}, nil); r.Status != 400 {
			t.Fatalf("duplicate ids: %d %s", r.Status, r.Raw)
		}
	})
}

// attemptRow is one attempt as returned by GET .../results.
type attemptRow struct {
	payment string
	pass    int
	no      int
	result  string
	reason  string
}

func resultAttempts(r response) []attemptRow {
	var out []attemptRow
	for _, a := range r.Body["attempts"].([]any) {
		m := a.(map[string]any)
		reason, _ := m["reason"].(string)
		out = append(out, attemptRow{m["payment_id"].(string), int(m["pass_no"].(float64)), int(m["attempt_no"].(float64)), m["result"].(string), reason})
	}
	return out
}

// Chain: A->B cannot settle until money reaches A through B->C and C->A.
//
//	A = 0, B = 100, C = 0, D = 0. FIFO order: P1 A->B 100, P2 C->A 100, P3 B->C 100, P4 D->A 100.
//	pass 1: P1 no, P2 no, P3 SETTLED (C=100), P4 no
//	pass 2: P1 no, P2 SETTLED (A=100), P4 no
//	pass 3: P1 SETTLED (B=100), P4 no
//	pass 4: P4 no -> nothing settled -> stop. P4 stays DELAYED.
func TestBatchMultiPassChain(t *testing.T) {
	c := newAPI(t)
	pool := c.pool
	a, aAcc := simBank(t, pool, 0)
	b, bAcc := simBank(t, pool, 100)
	cb, cAcc := simBank(t, pool, 0)
	d, _ := simBank(t, pool, 0)
	p1 := queuedPayment(t, pool, a, b, 100)
	p2 := queuedPayment(t, pool, cb, a, 100)
	p3 := queuedPayment(t, pool, b, cb, 100)
	p4 := queuedPayment(t, pool, d, a, 100)
	label := map[string]string{p1: "P1 A->B", p2: "P2 C->A", p3: "P3 B->C", p4: "P4 D->A"}

	id := c.mustStatus(c.createBatch("FIFO", []string{p4, p3, p2, p1}), 201).str("id")
	c.mustStatus(c.do("POST", "/api/v1/clearing/batches/"+id+"/calculate", nil, nil), 200)
	run := c.runBatch(id)

	got := resultAttempts(run)
	var lines []string
	for _, at := range got {
		code, _, _ := strings.Cut(at.reason, ":")
		lines = append(lines, fmt.Sprintf("pass %d  %s  attempt %d  %s %s", at.pass, label[at.payment], at.no, at.result, code))
	}
	t.Logf("attempt sequence:\n  %s", strings.Join(lines, "\n  "))

	type step struct {
		p, result string
		pass      int
	}
	want := []step{
		{p1, "QUEUED", 1}, {p2, "QUEUED", 1}, {p3, "SETTLED", 1}, {p4, "QUEUED", 1},
		{p1, "QUEUED", 2}, {p2, "SETTLED", 2}, {p4, "QUEUED", 2},
		{p1, "SETTLED", 3}, {p4, "QUEUED", 3},
		{p4, "QUEUED", 4},
	}
	if len(got) != len(want) {
		t.Fatalf("%d attempts, want %d", len(got), len(want))
	}
	for i, w := range want {
		if got[i].payment != w.p || got[i].result != w.result || got[i].pass != w.pass {
			t.Fatalf("attempt %d = %s pass %d %s, want %s pass %d %s", i+1, label[got[i].payment], got[i].pass, got[i].result,
				label[w.p], w.pass, w.result)
		}
	}
	s := run.Body["summary"].(map[string]any)
	if s["passes"] != float64(4) || s["settled_count"] != float64(3) || s["unsettled_count"] != float64(1) {
		t.Fatalf("summary %v", s)
	}
	if st, r := paymentStatus(t, pool, p4); st != "DELAYED" || !strings.HasPrefix(r, "INSUFFICIENT_LIQUIDITY") {
		t.Fatalf("P4: %s %q", st, r)
	}
	if bal := []int64{balance(t, pool, aAcc), balance(t, pool, bAcc), balance(t, pool, cAcc)}; !slices.Equal(bal, []int64{0, 100, 0}) {
		t.Fatalf("balances A,B,C = %v, want [0 100 0]", bal)
	}
	t.Logf("summary: %v", s)
	assertLedgerConsistent(t, pool)
}

// L15: the same scenario built twice on fresh banks gives the same attempt sequence.
func TestBatchDeterminismL15(t *testing.T) {
	c := newAPI(t)
	pool := c.pool
	type spec struct {
		from, to int
		amount   int64
		priority int
	}
	specs := []spec{
		{0, 1, 700, 2}, {1, 2, 300, 5}, {2, 3, 900, 1}, {3, 0, 400, 4},
		{0, 2, 250, 3}, {1, 0, 650, 3}, {2, 1, 100, 5}, {3, 1, 800, 2},
		{0, 3, 500, 4}, {2, 0, 350, 1}, {1, 3, 450, 3}, {3, 2, 150, 5},
	}
	funds := []int64{600, 200, 1000, 300}

	scenario := func() ([]string, map[string]any) {
		banks := make([]string, len(funds))
		for i, f := range funds {
			banks[i], _ = simBank(t, pool, f)
		}
		label := map[string]string{}
		var ids []string
		for i, s := range specs {
			id := queuedPayment(t, pool, banks[s.from], banks[s.to], s.amount)
			if _, err := pool.Exec(context.Background(), `UPDATE payments SET priority = $2 WHERE id = $1`, id, s.priority); err != nil {
				t.Fatal(err)
			}
			label[id] = fmt.Sprintf("p%02d", i)
			ids = append(ids, id)
		}
		id := c.mustStatus(c.createBatch("PRIORITY", ids), 201).str("id")
		calc := c.mustStatus(c.do("POST", "/api/v1/clearing/batches/"+id+"/calculate", nil, nil), 200)
		res := c.runBatch(id)
		var seq []string
		for _, a := range resultAttempts(res) {
			code, _, _ := strings.Cut(a.reason, ":")
			seq = append(seq, fmt.Sprintf("%s/pass%d/#%d/%s/%s", label[a.payment], a.pass, a.no, a.result, code))
		}
		cl := calc.Body["clearing"].(map[string]any)
		totals := map[string]any{"gross": cl["gross_total_minor"], "bilateral": cl["bilateral_net_total_minor"], "net": cl["multilateral_net_total_minor"]}
		return seq, totals
	}

	first, totals1 := scenario()
	second, totals2 := scenario()
	t.Logf("run 1: %d attempts: %v", len(first), first)
	if !slices.Equal(first, second) {
		t.Fatalf("attempt sequences differ:\n run 1: %v\n run 2: %v", first, second)
	}
	if fmt.Sprint(totals1) != fmt.Sprint(totals2) {
		t.Fatalf("clearing totals differ: %v vs %v", totals1, totals2)
	}
	// The scenario must actually exercise retries, or the comparison proves little.
	passes := 0
	for _, s := range first {
		if strings.Contains(s, "/pass2/") {
			passes = 2
		}
	}
	if passes < 2 || !slices.ContainsFunc(first, func(s string) bool { return strings.Contains(s, "/QUEUED/") }) {
		t.Fatalf("scenario too easy: %v", first)
	}
	t.Logf("identical in both runs; clearing totals %v", totals1)
}
