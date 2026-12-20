package tests

// Phase 3 step 5b: liquidity (L11), compensation (L10), ledger/queue/attempts
// reads, batch cancel and marking a stale RUNNING batch FAILED.

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/clearset/backend/internal/batch"
)

func (c *apiClient) liquidity(accountID, key, direction string, amount int64) response {
	c.t.Helper()
	var h map[string]string
	if key != "" {
		h = keyHdr(key)
	}
	return c.do("POST", "/api/v1/accounts/"+accountID+"/liquidity",
		map[string]any{"direction": direction, "amount_minor": amount, "reason": "simulated test liquidity"}, h)
}

func (c *apiClient) compensateAPI(id, reason string) response {
	c.t.Helper()
	return c.do("POST", "/api/v1/settlement/ledger/"+id+"/compensate", map[string]any{"reason": reason}, nil)
}

func details(r response) map[string]any {
	d, _ := r.Body["error"].(map[string]any)["details"].(map[string]any)
	return d
}

func entriesOf(m map[string]any) map[string][2]int64 {
	out := map[string][2]int64{}
	for _, e := range m["entries"].([]any) {
		em := e.(map[string]any)
		cur := out[em["account_id"].(string)]
		out[em["account_id"].(string)] = [2]int64{cur[0] + int64(em["debit_minor"].(float64)), cur[1] + int64(em["credit_minor"].(float64))}
	}
	return out
}

func totalBalance(t *testing.T, c *apiClient) int {
	t.Helper()
	return c.count(`SELECT COALESCE(sum(available_balance), 0)::int FROM accounts`)
}

// ---- L11: liquidity ----------------------------------------------------------------

func TestLiquidityL11(t *testing.T) {
	c := newAPI(t)
	pool := c.pool
	_, acc := simBank(t, pool, 0)
	fund := fundingAccount(t, pool)
	liqCount := func() int {
		return c.count(`SELECT count(*) FROM ledger_transactions t JOIN ledger_entries e ON e.ledger_transaction_id = t.id
			WHERE t.transaction_type = 'LIQUIDITY_ADJUSTMENT' AND e.account_id = $1`, acc)
	}

	t.Run("top up writes balanced entries and conserves money", func(t *testing.T) {
		fundBefore := balance(t, pool, fund)
		k := newKey()
		r := c.mustStatus(c.liquidity(acc, k, "TOP_UP", 10_000), 201)
		lt := r.Body["ledger_transaction"].(map[string]any)
		e := entriesOf(lt)
		if len(e) != 2 || e[acc] != [2]int64{0, 10_000} || e[fund] != [2]int64{10_000, 0} {
			t.Fatalf("entries %v, want credit %s 10000 and debit funding 10000", e, acc)
		}
		if lt["transaction_type"] != "LIQUIDITY_ADJUSTMENT" || r.Header.Get("Idempotency-Replayed") != "" {
			t.Fatalf("type %v replayed header %q", lt["transaction_type"], r.Header.Get("Idempotency-Replayed"))
		}
		if got := r.Body["account"].(map[string]any)["available_balance_minor"]; got != float64(10_000) {
			t.Fatalf("account balance in response %v", got)
		}
		if b, fb := balance(t, pool, acc), balance(t, pool, fund); b != 10_000 || fb != fundBefore-10_000 {
			t.Fatalf("balances account %d funding %d (before %d)", b, fb, fundBefore)
		}
		if s := totalBalance(t, c); s != 0 {
			t.Fatalf("sum of all balances = %d, want 0 (conservation)", s)
		}
		if !c.keyExists(k) {
			t.Fatal("idempotency key not stored")
		}
		if n := c.count(`SELECT count(*) FROM audit_events WHERE entity_id = $1 AND action = 'LIQUIDITY_ADJUSTED'`, acc); n != 1 {
			t.Fatalf("%d audit rows", n)
		}
	})

	t.Run("overdraw is 409 and writes nothing, key not consumed", func(t *testing.T) {
		before, ledgerRows := liqCount(), c.count(`SELECT count(*) FROM ledger_transactions`)
		k := newKey()
		r := c.mustStatus(c.liquidity(acc, k, "WITHDRAW", 10_001), 409)
		d := details(r)
		if r.errCode() != "insufficient_balance" || d["available_minor"] != float64(10_000) || d["requested_minor"] != float64(10_001) {
			t.Fatalf("got %s %v", r.errCode(), d)
		}
		if liqCount() != before || c.count(`SELECT count(*) FROM ledger_transactions`) != ledgerRows || balance(t, pool, acc) != 10_000 {
			t.Fatal("overdraw wrote something")
		}
		if c.keyExists(k) {
			t.Fatal("failed request consumed the idempotency key")
		}
		// The key is still free: the corrected request succeeds with it.
		c.mustStatus(c.liquidity(acc, k, "WITHDRAW", 4_000), 201)
		if b := balance(t, pool, acc); b != 6_000 {
			t.Fatalf("balance %d, want 6000", b)
		}
	})

	t.Run("replay returns the same transaction and writes nothing", func(t *testing.T) {
		k := newKey()
		first := c.mustStatus(c.liquidity(acc, k, "TOP_UP", 500), 201)
		before := liqCount()
		again := c.mustStatus(c.liquidity(acc, k, "TOP_UP", 500), 201)
		id1 := first.Body["ledger_transaction"].(map[string]any)["id"]
		id2 := again.Body["ledger_transaction"].(map[string]any)["id"]
		if id1 != id2 || again.Header.Get("Idempotency-Replayed") != "true" {
			t.Fatalf("replay: ids %v/%v, header %q", id1, id2, again.Header.Get("Idempotency-Replayed"))
		}
		if liqCount() != before || balance(t, pool, acc) != 6_500 {
			t.Fatalf("replay wrote: %d transactions (was %d), balance %d", liqCount(), before, balance(t, pool, acc))
		}
	})

	t.Run("concurrent requests with one key create one transaction", func(t *testing.T) {
		k := newKey()
		before := liqCount()
		statuses := concurrent(t, 10, func(int) (response, error) {
			return c.send("POST", "/api/v1/accounts/"+acc+"/liquidity",
				map[string]any{"direction": "TOP_UP", "amount_minor": 100, "reason": "simulated test liquidity"}, keyHdr(k))
		})
		if statuses[201] != 10 || liqCount() != before+1 {
			t.Fatalf("statuses %v, %d new transactions, want 10x201 and 1", statuses, liqCount()-before)
		}
	})

	t.Run("key reuse with a different request is 422", func(t *testing.T) {
		k := newKey()
		c.mustStatus(c.liquidity(acc, k, "TOP_UP", 700), 201)
		before := liqCount()
		for name, r := range map[string]response{
			"other amount":    c.liquidity(acc, k, "TOP_UP", 701),
			"other direction": c.liquidity(acc, k, "WITHDRAW", 700),
			"other account":   c.liquidity(func() string { _, a := simBank(t, pool, 0); return a }(), k, "TOP_UP", 700),
		} {
			if r.Status != 422 || r.errCode() != "idempotency_key_reused" {
				t.Fatalf("%s: %d %s", name, r.Status, r.Raw)
			}
		}
		if liqCount() != before {
			t.Fatal("rejected reuse wrote a transaction")
		}
		// The same key on another endpoint (and the other way round).
		payer, payee := c.bankPair()
		if r := c.do("POST", "/api/v1/payments", payBody(payer, payee, newRef()), keyHdr(k)); r.Status != 422 || r.errCode() != "idempotency_key_reused" {
			t.Fatalf("liquidity key on /payments: %d %s", r.Status, r.Raw)
		}
		pk := newKey()
		c.mustStatus(c.do("POST", "/api/v1/payments", payBody(payer, payee, newRef()), keyHdr(pk)), 201)
		if r := c.liquidity(acc, pk, "TOP_UP", 700); r.Status != 422 || r.errCode() != "idempotency_key_reused" {
			t.Fatalf("payment key on liquidity: %d %s", r.Status, r.Raw)
		}
	})

	t.Run("request validation", func(t *testing.T) {
		if r := c.liquidity(acc, "", "TOP_UP", 1); r.Status != 400 || r.errCode() != "idempotency_key_required" {
			t.Fatalf("no key: %d %s", r.Status, r.Raw)
		}
		r := c.do("POST", "/api/v1/accounts/"+acc+"/liquidity", map[string]any{"direction": "SIDEWAYS", "amount_minor": 0, "reason": " "}, keyHdr(newKey()))
		if r.Status != 400 || !slices.Equal(r.fieldErrors(), []string{"direction", "amount_minor", "reason"}) {
			t.Fatalf("bad body: %d %s", r.Status, r.Raw)
		}
		if r := c.do("POST", "/api/v1/accounts/"+acc+"/liquidity", `{"direction":"TOP_UP","amount_minor":1.5,"reason":"x"}`, keyHdr(newKey())); r.Status != 400 {
			t.Fatalf("fractional amount: %d %s", r.Status, r.Raw)
		}
		if r := c.liquidity(fund, newKey(), "TOP_UP", 1); r.Status != 422 || r.errCode() != "funding_source_not_adjustable" {
			t.Fatalf("funding source: %d %s", r.Status, r.Raw)
		}
		if r := c.liquidity("00000000-0000-4000-8000-000000000000", newKey(), "TOP_UP", 1); r.Status != 404 || r.errCode() != "account_not_found" {
			t.Fatalf("unknown account: %d %s", r.Status, r.Raw)
		}
	})
	assertLedgerConsistent(t, pool)
}

// ---- L10: compensation -------------------------------------------------------------

func TestCompensationL10(t *testing.T) {
	c := newAPI(t)
	pool := c.pool
	a, aAcc := simBank(t, pool, 1_000)
	b, bAcc := simBank(t, pool, 0)
	pid := queuedPayment(t, pool, a, b, 1_000)
	if at := settleOnce(t, pool, newBatch(t, pool), pid); at.Result != "SETTLED" {
		t.Fatalf("setup settle: %s", at.Result)
	}
	list := c.mustStatus(c.do("GET", "/api/v1/settlement/ledger?type=SETTLEMENT&payment_id="+pid, nil, nil), 200).data()
	if len(list) != 1 {
		t.Fatalf("%d settlement transactions", len(list))
	}
	settlementID := list[0]["id"].(string)
	compCount := func() int {
		return c.count(`SELECT count(*) FROM ledger_transactions WHERE compensates_id = $1`, settlementID)
	}

	t.Run("409 when the payee no longer has the money", func(t *testing.T) {
		c.mustStatus(c.liquidity(bAcc, newKey(), "WITHDRAW", 600), 201) // payee spent 600
		r := c.mustStatus(c.compensateAPI(settlementID, "simulated operator correction"), 409)
		if r.errCode() != "compensation_insufficient_balance" {
			t.Fatalf("code %s", r.errCode())
		}
		accs := details(r)["accounts"].([]any)
		s := accs[0].(map[string]any)
		if len(accs) != 1 || s["account_id"] != bAcc || s["required_minor"] != float64(1_000) || s["available_minor"] != float64(400) {
			t.Fatalf("shortfall %v", accs)
		}
		t.Logf("409 message: %s", r.Body["error"].(map[string]any)["message"])
		if compCount() != 0 || balance(t, pool, aAcc) != 0 || balance(t, pool, bAcc) != 400 {
			t.Fatal("rejected compensation wrote something")
		}
		if p := c.mustStatus(c.do("GET", "/api/v1/payments/"+pid, nil, nil), 200); p.Body["reversed"] != false {
			t.Fatal("payment marked reversed after a rejected compensation")
		}
	})

	t.Run("succeeds once the payee is funded again, exact mirror", func(t *testing.T) {
		c.mustStatus(c.liquidity(bAcc, newKey(), "TOP_UP", 600), 201)
		r := c.mustStatus(c.compensateAPI(settlementID, "simulated operator correction"), 201)
		if r.str("transaction_type") != "COMPENSATION" || r.str("compensates_id") != settlementID || r.str("payment_id") != pid {
			t.Fatalf("compensation %s", r.Raw)
		}
		if e := entriesOf(r.Body); e[bAcc] != [2]int64{1_000, 0} || e[aAcc] != [2]int64{0, 1_000} || len(e) != 2 {
			t.Fatalf("mirror entries %v", e)
		}
		if balance(t, pool, aAcc) != 1_000 || balance(t, pool, bAcc) != 0 {
			t.Fatalf("balances A %d B %d", balance(t, pool, aAcc), balance(t, pool, bAcc))
		}
		p := c.mustStatus(c.do("GET", "/api/v1/payments/"+pid, nil, nil), 200)
		if p.str("status") != "SETTLED" || p.Body["reversed"] != true {
			t.Fatalf("payment %s reversed %v", p.str("status"), p.Body["reversed"])
		}
		found := false
		for _, e := range c.history(pid) {
			found = found || e["action"] == "SETTLEMENT_REVERSED"
		}
		if !found {
			t.Fatal("no SETTLEMENT_REVERSED in payment history")
		}
		orig := c.mustStatus(c.do("GET", "/api/v1/settlement/ledger/"+settlementID, nil, nil), 200)
		if orig.str("compensated_by_id") != r.str("id") {
			t.Fatalf("original compensated_by_id %q", orig.str("compensated_by_id"))
		}

		// At most one correction.
		again := c.mustStatus(c.compensateAPI(settlementID, "again"), 409)
		if again.errCode() != "already_compensated" || details(again)["compensated_by_id"] != r.str("id") {
			t.Fatalf("second compensation: %s", again.Raw)
		}
		// A compensation cannot itself be compensated.
		if cc := c.compensateAPI(r.str("id"), "undo the undo"); cc.Status != 409 || cc.errCode() != "cannot_compensate_compensation" {
			t.Fatalf("compensate a compensation: %d %s", cc.Status, cc.Raw)
		}
		if compCount() != 1 {
			t.Fatalf("%d compensations", compCount())
		}
	})

	t.Run("concurrent compensations of one transaction: exactly one succeeds", func(t *testing.T) {
		_, acc := simBank(t, pool, 0)
		top := c.mustStatus(c.liquidity(acc, newKey(), "TOP_UP", 300), 201).Body["ledger_transaction"].(map[string]any)["id"].(string)
		rs := c.sendConcurrently(8, "POST", "/api/v1/settlement/ledger/"+top+"/compensate", func(int) any {
			return map[string]any{"reason": "simulated concurrent correction"}
		})
		tally := map[string]int{}
		for _, r := range rs {
			tally[fmt.Sprintf("%d %s", r.Status, r.errCode())]++
		}
		if tally["201 "] != 1 || tally["409 already_compensated"] != 7 {
			t.Fatalf("tally %v", tally)
		}
		if n := c.count(`SELECT count(*) FROM ledger_transactions WHERE compensates_id = $1`, top); n != 1 || balance(t, pool, acc) != 0 {
			t.Fatalf("%d compensations, balance %d", n, balance(t, pool, acc))
		}
	})

	t.Run("errors", func(t *testing.T) {
		if r := c.compensateAPI("00000000-0000-4000-8000-000000000000", "x"); r.Status != 404 || r.errCode() != "ledger_transaction_not_found" {
			t.Fatalf("unknown: %d %s", r.Status, r.Raw)
		}
		if r := c.compensateAPI(settlementID, "  "); r.Status != 400 {
			t.Fatalf("empty reason: %d %s", r.Status, r.Raw)
		}
	})
	if s := totalBalance(t, c); s != 0 {
		t.Fatalf("sum of balances %d", s)
	}
	assertLedgerConsistent(t, pool)
}

// ---- reads: ledger list, queue, attempts --------------------------------------------

func TestLedgerQueueAttemptsReads(t *testing.T) {
	c := newAPI(t)
	pool := c.pool
	a, aAcc := simBank(t, pool, 0)
	b, _ := simBank(t, pool, 0)
	var created []string
	for i := range 3 {
		r := c.mustStatus(c.liquidity(aAcc, newKey(), "TOP_UP", int64(100+i)), 201)
		created = append(created, r.Body["ledger_transaction"].(map[string]any)["id"].(string))
	}

	t.Run("ledger list: account filter, newest first, keyset pages", func(t *testing.T) {
		var seen []string
		cursor := ""
		for page := 0; page < 10; page++ {
			path := "/api/v1/settlement/ledger?limit=1&type=LIQUIDITY_ADJUSTMENT&type=COMPENSATION&account_id=" + aAcc
			if cursor != "" {
				path += "&cursor=" + cursor
			}
			r := c.mustStatus(c.do("GET", path, nil, nil), 200)
			for _, d := range r.data() {
				seen = append(seen, d["id"].(string))
				if _, ok := entriesOf(d)[aAcc]; !ok {
					t.Fatalf("transaction %v does not touch the account", d["id"])
				}
			}
			if cursor = r.nextCursor(); cursor == "" {
				break
			}
		}
		want := slices.Clone(created)
		slices.Reverse(want)
		if !slices.Equal(seen, want) {
			t.Fatalf("pages gave %v, want newest first %v", seen, want)
		}
		if r := c.do("GET", "/api/v1/settlement/ledger?type=SETTLEMENT&account_id="+aAcc, nil, nil); len(r.data()) != 0 {
			t.Fatalf("type filter: %d rows", len(r.data()))
		}
		for _, q := range []string{"type=NOPE", "account_id=x", "stauts=1", "cursor=garbage"} {
			if r := c.do("GET", "/api/v1/settlement/ledger?"+q, nil, nil); r.Status != 400 {
				t.Fatalf("?%s: %d", q, r.Status)
			}
		}
		if r := c.do("GET", "/api/v1/settlement/ledger/00000000-0000-4000-8000-000000000000", nil, nil); r.Status != 404 {
			t.Fatalf("unknown id: %d", r.Status)
		}
	})

	t.Run("queue and attempts", func(t *testing.T) {
		c.mustStatus(c.liquidity(aAcc, newKey(), "WITHDRAW", balance(t, pool, aAcc)), 201) // A cannot pay
		p1 := queuedPayment(t, pool, a, b, 50)                                             // never attempted
		p2 := queuedPayment(t, pool, a, b, 60)                                             // attempted twice, DELAYED
		bt := newBatch(t, pool)
		at1 := settleOnce(t, pool, bt, p2)
		at2 := settleOnce(t, pool, bt, p2)
		if at1.Result != "QUEUED" || at2.Result != "QUEUED" {
			t.Fatalf("setup attempts %s %s", at1.Result, at2.Result)
		}

		q := c.mustStatus(c.do("GET", "/api/v1/settlement/queue?bank_id="+b, nil, nil), 200).data()
		if len(q) != 2 || q[0]["id"] != p1 || q[1]["id"] != p2 {
			t.Fatalf("queue for bank B: %v, want [p1 p2] oldest first", q)
		}
		if q[0]["latest_attempt"] != nil || q[0]["status"] != "QUEUED" {
			t.Fatalf("p1: %v", q[0])
		}
		la := q[1]["latest_attempt"].(map[string]any)
		if q[1]["status"] != "DELAYED" || la["attempt_no"] != float64(2) || la["result"] != "QUEUED" ||
			!strings.HasPrefix(la["reason"].(string), "INSUFFICIENT_LIQUIDITY") {
			t.Fatalf("p2: %v", q[1])
		}
		if d := c.mustStatus(c.do("GET", "/api/v1/settlement/queue?status=DELAYED&bank_id="+b, nil, nil), 200).data(); len(d) != 1 || d[0]["id"] != p2 {
			t.Fatalf("status filter: %v", d)
		}
		page1 := c.mustStatus(c.do("GET", "/api/v1/settlement/queue?limit=1&bank_id="+b, nil, nil), 200)
		page2 := c.mustStatus(c.do("GET", "/api/v1/settlement/queue?limit=1&bank_id="+b+"&cursor="+page1.nextCursor(), nil, nil), 200)
		if page1.data()[0]["id"] != p1 || page2.data()[0]["id"] != p2 || page2.nextCursor() != "" {
			t.Fatal("queue pagination")
		}
		// Joining a batch shows up as open_batch_id.
		batchID := c.mustStatus(c.createBatch("FIFO", []string{p1}), 201).str("id")
		q = c.mustStatus(c.do("GET", "/api/v1/settlement/queue?bank_id="+b, nil, nil), 200).data()
		if q[0]["open_batch_id"] != batchID || q[1]["open_batch_id"] != nil {
			t.Fatalf("open_batch_id: %v / %v", q[0]["open_batch_id"], q[1]["open_batch_id"])
		}
		if r := c.do("GET", "/api/v1/settlement/queue?status=SETTLED", nil, nil); r.Status != 400 {
			t.Fatalf("status=SETTLED: %d", r.Status)
		}

		att := c.mustStatus(c.do("GET", "/api/v1/payments/"+p2+"/attempts", nil, nil), 200)
		rows := att.data()
		if len(rows) != 2 || rows[0]["attempt_no"] != float64(1) || rows[1]["attempt_no"] != float64(2) ||
			rows[0]["seq"].(float64) >= rows[1]["seq"].(float64) {
			t.Fatalf("attempts %s", att.Raw)
		}
		if r := c.mustStatus(c.do("GET", "/api/v1/payments/"+p1+"/attempts", nil, nil), 200); len(r.data()) != 0 {
			t.Fatal("p1 should have no attempts")
		}
		if r := c.do("GET", "/api/v1/payments/00000000-0000-4000-8000-000000000000/attempts", nil, nil); r.Status != 404 || r.errCode() != "payment_not_found" {
			t.Fatalf("unknown payment: %d %s", r.Status, r.Raw)
		}
	})
}

// ---- batch cancel and mark-failed ---------------------------------------------------

func TestBatchCancel(t *testing.T) {
	c := newAPI(t)
	pool := c.pool
	a, _ := simBank(t, pool, 1_000)
	b, _ := simBank(t, pool, 0)
	p1, p2 := queuedPayment(t, pool, a, b, 10), queuedPayment(t, pool, a, b, 20)
	cancel := func(id, reason string) response {
		return c.do("POST", "/api/v1/clearing/batches/"+id+"/cancel", map[string]any{"reason": reason}, nil)
	}

	// CREATED -> CANCELLED releases the payments.
	b1 := c.mustStatus(c.createBatch("FIFO", []string{p1, p2}), 201).str("id")
	if r := c.createBatch("FIFO", []string{p1}); r.Status != 409 || r.errCode() != "payment_in_open_batch" {
		t.Fatalf("payment should be held by b1: %d %s", r.Status, r.Raw)
	}
	r := c.mustStatus(cancel(b1, "simulated: wrong payments selected"), 200)
	if r.str("status") != "CANCELLED" || r.str("cancel_reason") != "simulated: wrong payments selected" || r.Body["completed_at"] == nil {
		t.Fatalf("cancelled batch %s", r.Raw)
	}
	if n := c.count(`SELECT count(*) FROM audit_events WHERE entity_id = $1 AND action = 'BATCH_CANCELLED'`, b1); n != 1 {
		t.Fatalf("%d audit rows", n)
	}
	for _, p := range []string{p1, p2} {
		if st, _ := paymentStatus(t, pool, p); st != "QUEUED" {
			t.Fatalf("payment status after cancel %s, want QUEUED (unchanged)", st)
		}
	}

	// The released payments join a new batch; CALCULATED -> CANCELLED too.
	b2 := c.mustStatus(c.createBatch("FIFO", []string{p1, p2}), 201).str("id")
	c.mustStatus(c.do("POST", "/api/v1/clearing/batches/"+b2+"/calculate", nil, nil), 200)
	if r := c.mustStatus(cancel(b2, "simulated: operator decision"), 200); r.str("status") != "CANCELLED" || r.Body["clearing"] == nil {
		t.Fatalf("cancel calculated: %s", r.Raw)
	}

	// Closed batches cannot be cancelled again, calculated or run.
	for name, r := range map[string]response{
		"cancel twice": cancel(b2, "again"),
		"run":          c.do("POST", "/api/v1/settlement/batches/"+b1+"/run", nil, nil),
		"calculate":    c.do("POST", "/api/v1/clearing/batches/"+b1+"/calculate", nil, nil),
	} {
		if r.Status != 409 || r.errCode() != "batch_status_conflict" {
			t.Fatalf("%s on CANCELLED: %d %s", name, r.Status, r.Raw)
		}
	}
	// A COMPLETED batch cannot be cancelled.
	b3 := c.mustStatus(c.createBatch("FIFO", []string{p1, p2}), 201).str("id")
	c.mustStatus(c.do("POST", "/api/v1/clearing/batches/"+b3+"/calculate", nil, nil), 200)
	c.runBatch(b3)
	if r := cancel(b3, "too late"); r.Status != 409 || r.errCode() != "batch_status_conflict" {
		t.Fatalf("cancel COMPLETED: %d %s", r.Status, r.Raw)
	}
	if r := cancel(b3, ""); r.Status != 400 {
		t.Fatalf("empty reason: %d", r.Status)
	}
	if r := cancel("00000000-0000-4000-8000-000000000000", "x"); r.Status != 404 {
		t.Fatalf("unknown batch: %d", r.Status)
	}
	// The database refuses the same thing directly.
	if _, err := pool.Exec(context.Background(), `UPDATE settlement_batches SET status = 'CANCELLED', cancel_reason = 'x' WHERE id = $1`, b3); err == nil {
		t.Fatal("database allowed COMPLETED -> CANCELLED")
	}
	listed := c.mustStatus(c.do("GET", "/api/v1/clearing/batches?status=CANCELLED&limit=100", nil, nil), 200).data()
	got := map[string]bool{}
	for _, d := range listed {
		if d["status"] != "CANCELLED" {
			t.Fatalf("status filter returned %v", d["status"])
		}
		got[d["id"].(string)] = true
	}
	if !got[b1] || !got[b2] {
		t.Fatal("status=CANCELLED filter misses the cancelled batches")
	}
	assertNoPaymentInTwoOpenBatches(t, pool)
}

func TestBatchMarkStaleRunFailed(t *testing.T) {
	c := newAPI(t)
	pool := c.pool
	ctx := context.Background()
	a, _ := simBank(t, pool, 1_000)
	b, _ := simBank(t, pool, 0)
	p := queuedPayment(t, pool, a, b, 10)
	markFailed := func(id, reason string) response {
		return c.do("POST", "/api/v1/settlement/batches/"+id+"/mark-failed", map[string]any{"reason": reason}, nil)
	}

	id := c.mustStatus(c.createBatch("FIFO", []string{p}), 201).str("id")
	if r := markFailed(id, "x"); r.Status != 409 || r.errCode() != "batch_status_conflict" {
		t.Fatalf("mark-failed on CREATED: %d %s", r.Status, r.Raw)
	}
	c.mustStatus(c.do("POST", "/api/v1/clearing/batches/"+id+"/calculate", nil, nil), 200)
	// Simulate a server that crashed mid-run: RUNNING, but no runner holds the lock.
	if _, err := pool.Exec(ctx, `UPDATE settlement_batches SET status = 'RUNNING', started_at = now() WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}

	// While a live runner holds the run lock, it is refused.
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(`+batch.RunLockSQL+`)`, id); err != nil {
		t.Fatal(err)
	}
	r := markFailed(id, "simulated: runner presumed dead")
	if r.Status != 409 || r.errCode() != "batch_run_in_progress" {
		t.Fatalf("mark-failed with a live runner: %d %s", r.Status, r.Raw)
	}
	if r := c.do("POST", "/api/v1/settlement/batches/"+id+"/run", nil, nil); r.Status != 409 || r.errCode() != "batch_run_in_progress" {
		t.Fatalf("second run while locked: %d %s", r.Status, r.Raw)
	}
	if st := c.mustStatus(c.do("GET", "/api/v1/clearing/batches/"+id, nil, nil), 200).str("status"); st != "RUNNING" {
		t.Fatalf("status %s", st)
	}
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_unlock(`+batch.RunLockSQL+`)`, id); err != nil {
		t.Fatal(err)
	}
	conn.Release()

	// Runner gone: FAILED with the reason; the payment is released.
	r = c.mustStatus(markFailed(id, "simulated: runner crashed"), 200)
	if r.str("status") != "FAILED" || r.str("failure_reason") != "MARKED_FAILED: simulated: runner crashed" || r.Body["completed_at"] == nil {
		t.Fatalf("marked failed: %s", r.Raw)
	}
	if n := c.count(`SELECT count(*) FROM audit_events WHERE entity_id = $1 AND action = 'BATCH_MARKED_FAILED'`, id); n != 1 {
		t.Fatalf("%d audit rows", n)
	}
	if r := markFailed(id, "again"); r.Status != 409 || r.errCode() != "batch_status_conflict" {
		t.Fatalf("mark-failed twice: %d %s", r.Status, r.Raw)
	}
	next := c.mustStatus(c.createBatch("FIFO", []string{p}), 201).str("id")
	c.mustStatus(c.do("POST", "/api/v1/clearing/batches/"+next+"/calculate", nil, nil), 200)
	run := c.runBatch(next)
	if st, _ := paymentStatus(t, pool, p); st != "SETTLED" {
		t.Fatalf("payment after rerun in a new batch: %s; %s", st, run.Raw)
	}

	// A finished run releases its lock (a later mark-failed would be able to take it).
	conn, err = pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	// The background run releases the lock just after writing COMPLETED.
	var free bool
	for deadline := time.Now().Add(2 * time.Second); !free && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(`+batch.RunLockSQL+`)`, next).Scan(&free); err != nil {
			t.Fatal(err)
		}
	}
	if !free {
		t.Fatal("run lock still held 2s after the run finished")
	}
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_unlock_all()`); err != nil {
		t.Fatal(err)
	}
}
