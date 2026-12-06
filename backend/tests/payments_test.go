package tests

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/clearset/backend/internal/payment"
)

var refSeq int

func newRef() string {
	refSeq++
	return fmt.Sprintf("SIM-%d-%d", time.Now().UnixNano(), refSeq)
}

func newKey() string { return "key-" + newRef() }

func payBody(payer, payee, ref string) map[string]any {
	return map[string]any{"external_ref": ref, "payer_bank_id": payer, "payee_bank_id": payee,
		"amount_minor": 1_000_000, "currency": "INR", "priority": 3}
}

func keyHdr(k string) map[string]string { return map[string]string{"Idempotency-Key": k} }

// bankPair creates two ACTIVE banks with INR accounts.
func (c *apiClient) bankPair() (string, string) {
	return c.createBank("", true), c.createBank("", true)
}

func (c *apiClient) paymentsFor(payer string) int {
	return c.count(`SELECT count(*) FROM payments WHERE payer_bank_id = $1`, payer)
}

func (c *apiClient) keyExists(k string) bool {
	return c.count(`SELECT count(*) FROM idempotency_keys WHERE key = $1`, k) == 1
}

func (c *apiClient) history(id string) []map[string]any {
	r := c.mustStatus(c.do("GET", "/api/v1/payments/"+id+"/history", nil, nil), 200)
	var out []map[string]any
	for _, e := range r.Body["events"].([]any) {
		out = append(out, e.(map[string]any))
	}
	return out
}

func TestPaymentCreate(t *testing.T) {
	c := newAPI(t)
	payer, payee := c.bankPair()

	t.Run("happy path ends QUEUED with ordered history", func(t *testing.T) {
		body := payBody(payer, payee, newRef())
		body["amount_minor"] = 999_999_999_999_999 // near the cap: must round-trip exactly
		r := c.mustStatus(c.do("POST", "/api/v1/payments", body, keyHdr(newKey())), 201)
		if r.str("status") != "QUEUED" || r.Body["status_reason"] != nil {
			t.Fatalf("payment = %s", r.Raw)
		}
		if !strings.Contains(string(r.Raw), `"amount_minor":999999999999999`) {
			t.Fatalf("amount not returned as exact integer: %s", r.Raw)
		}
		if r.Header.Get("Location") != "/api/v1/payments/"+r.str("id") || r.Header.Get("Idempotency-Replayed") != "" {
			t.Errorf("headers = %v", r.Header)
		}
		got := c.mustStatus(c.do("GET", "/api/v1/payments/"+r.str("id"), nil, nil), 200)
		if got.str("status") != "QUEUED" || got.Body["priority"].(float64) != 3 {
			t.Errorf("GET = %s", got.Raw)
		}
		h := c.history(r.str("id"))
		var steps []string
		var lastSeq float64
		for _, e := range h {
			from, _ := e["from_status"].(string)
			steps = append(steps, from+">"+e["to_status"].(string))
			if e["seq"].(float64) <= lastSeq {
				t.Errorf("history not strictly ordered by seq")
			}
			lastSeq = e["seq"].(float64)
		}
		if !slices.Equal(steps, []string{">RECEIVED", "RECEIVED>VALIDATED", "VALIDATED>QUEUED"}) {
			t.Fatalf("history = %v", steps)
		}
	})

	t.Run("I1/I2: invalid input stores nothing", func(t *testing.T) {
		before := c.paymentsFor(payer)
		cases := map[string]string{
			"fraction":     `{"external_ref":"x1","payer_bank_id":"` + payer + `","payee_bank_id":"` + payee + `","amount_minor":1.5,"currency":"INR"}`,
			"exponent":     `{"external_ref":"x2","payer_bank_id":"` + payer + `","payee_bank_id":"` + payee + `","amount_minor":1e3,"currency":"INR"}`,
			"string":       `{"external_ref":"x3","payer_bank_id":"` + payer + `","payee_bank_id":"` + payee + `","amount_minor":"100","currency":"INR"}`,
			"zero":         `{"external_ref":"x4","payer_bank_id":"` + payer + `","payee_bank_id":"` + payee + `","amount_minor":0,"currency":"INR"}`,
			"negative":     `{"external_ref":"x5","payer_bank_id":"` + payer + `","payee_bank_id":"` + payee + `","amount_minor":-5,"currency":"INR"}`,
			"over cap":     `{"external_ref":"x6","payer_bank_id":"` + payer + `","payee_bank_id":"` + payee + `","amount_minor":1000000000000001,"currency":"INR"}`,
			"null":         `{"external_ref":"x7","payer_bank_id":"` + payer + `","payee_bank_id":"` + payee + `","amount_minor":null,"currency":"INR"}`,
			"missing":      `{"external_ref":"x8","payer_bank_id":"` + payer + `","payee_bank_id":"` + payee + `","currency":"INR"}`,
			"unknown":      `{"external_ref":"x9","payer_bank_id":"` + payer + `","payee_bank_id":"` + payee + `","amount_minor":5,"currency":"INR","status":"SETTLED"}`,
			"two objects":  `{"external_ref":"x10"}{"external_ref":"x11"}`,
			"malformed":    `{"external_ref":`,
			"same banks":   `{"external_ref":"x12","payer_bank_id":"` + payer + `","payee_bank_id":"` + payer + `","amount_minor":5,"currency":"INR"}`,
			"currency":     `{"external_ref":"x13","payer_bank_id":"` + payer + `","payee_bank_id":"` + payee + `","amount_minor":5,"currency":"USD"}`,
			"priority":     `{"external_ref":"x14","payer_bank_id":"` + payer + `","payee_bank_id":"` + payee + `","amount_minor":5,"currency":"INR","priority":6}`,
			"bad deadline": `{"external_ref":"x15","payer_bank_id":"` + payer + `","payee_bank_id":"` + payee + `","amount_minor":5,"currency":"INR","deadline_at":"soon"}`,
		}
		for name, body := range cases {
			k := newKey()
			r := c.do("POST", "/api/v1/payments", body, keyHdr(k))
			if r.Status != 400 {
				t.Errorf("%s: status %d, want 400: %s", name, r.Status, r.Raw)
			}
			if c.keyExists(k) {
				t.Errorf("%s: idempotency key was stored", name)
			}
		}
		big := `{"external_ref":"` + strings.Repeat("a", 70000) + `"}`
		if r := c.do("POST", "/api/v1/payments", big, keyHdr(newKey())); r.Status != 413 {
			t.Errorf("oversized body: %d", r.Status)
		}
		if r := c.do("POST", "/api/v1/payments", payBody(payer, payee, newRef()),
			map[string]string{"Idempotency-Key": newKey(), "Content-Type": "text/plain"}); r.Status != 415 {
			t.Errorf("text/plain: %d", r.Status)
		}
		if after := c.paymentsFor(payer); after != before {
			t.Fatalf("invalid requests created %d payments", after-before)
		}
	})

	t.Run("idempotency key header rules", func(t *testing.T) {
		body := payBody(payer, payee, newRef())
		if r := c.do("POST", "/api/v1/payments", body, nil); r.Status != 400 || r.errCode() != "idempotency_key_required" {
			t.Errorf("missing key: %d %s", r.Status, r.Raw)
		}
		for _, bad := range []string{"has space", strings.Repeat("k", 256), "naïve"} {
			if r := c.do("POST", "/api/v1/payments", body, keyHdr(bad)); r.Status != 400 || r.errCode() != "idempotency_key_invalid" {
				t.Errorf("key %q: %d %s", bad, r.Status, r.Raw)
			}
		}
	})

	t.Run("I3: deadline in the past and unknown banks", func(t *testing.T) {
		body := payBody(payer, payee, newRef())
		body["deadline_at"] = time.Now().Add(-time.Minute).Format(time.RFC3339)
		k := newKey()
		r := c.do("POST", "/api/v1/payments", body, keyHdr(k))
		if r.Status != 400 || !slices.Contains(r.fieldErrors(), "deadline_at") || c.keyExists(k) {
			t.Errorf("past deadline: %d %s keyStored=%v", r.Status, r.Raw, c.keyExists(k))
		}
		unknown := "00000000-0000-0000-0000-000000000000"
		r = c.do("POST", "/api/v1/payments", payBody(payer, unknown, newRef()), keyHdr(newKey()))
		if r.Status != 422 || r.errCode() != "bank_not_found" || !slices.Equal(r.fieldErrors(), []string{"payee_bank_id"}) {
			t.Errorf("unknown payee: %d %s", r.Status, r.Raw)
		}
	})

	t.Run("business rules reject with reason codes", func(t *testing.T) {
		paused := c.createBank("PAUSED", true)
		offline := c.createBank("OFFLINE", true)
		noAccount := c.createBank("", false)
		cases := []struct{ payer, payee, code string }{
			{paused, payee, payment.ReasonPayerNotActive},
			{payer, offline, payment.ReasonPayeeNotActive},
			{noAccount, payee, payment.ReasonNoPayerAccount},
			{payer, noAccount, payment.ReasonNoPayeeAccount},
		}
		for _, tc := range cases {
			r := c.mustStatus(c.do("POST", "/api/v1/payments", payBody(tc.payer, tc.payee, newRef()), keyHdr(newKey())), 201)
			reason, _ := r.Body["status_reason"].(string)
			if r.str("status") != "REJECTED" || !strings.HasPrefix(reason, tc.code+":") {
				t.Errorf("%s: got %s / %q", tc.code, r.str("status"), reason)
				continue
			}
			h := c.history(r.str("id"))
			last := h[len(h)-1]
			if len(h) != 2 || last["from_status"] != "RECEIVED" || last["to_status"] != "REJECTED" || last["status_reason"] != reason {
				t.Errorf("%s: history = %v", tc.code, h)
			}
		}
	})

	t.Run("get and history 404/400", func(t *testing.T) {
		missing := "00000000-0000-0000-0000-000000000000"
		if r := c.do("GET", "/api/v1/payments/"+missing, nil, nil); r.Status != 404 || r.errCode() != "payment_not_found" {
			t.Errorf("get: %d %s", r.Status, r.Raw)
		}
		if r := c.do("GET", "/api/v1/payments/"+missing+"/history", nil, nil); r.Status != 404 {
			t.Errorf("history: %d %s", r.Status, r.Raw)
		}
		if r := c.do("GET", "/api/v1/payments/xyz", nil, nil); r.Status != 400 {
			t.Errorf("bad id: %d", r.Status)
		}
	})
}

func TestDuplicateDetection(t *testing.T) {
	c := newAPI(t)
	payer, payee := c.bankPair()

	t.Run("I4: sequential duplicate is 409 with existing id", func(t *testing.T) {
		ref := newRef()
		first := c.mustStatus(c.do("POST", "/api/v1/payments", payBody(payer, payee, ref), keyHdr(newKey())), 201)
		dup := c.do("POST", "/api/v1/payments", payBody(payer, payee, ref), keyHdr(newKey()))
		if dup.Status != 409 || dup.errCode() != "duplicate_payment" {
			t.Fatalf("dup: %d %s", dup.Status, dup.Raw)
		}
		if dup.Body["error"].(map[string]any)["details"].(map[string]any)["existing_payment_id"] != first.str("id") {
			t.Errorf("existing_payment_id mismatch: %s", dup.Raw)
		}
		// Same ref from a different payer is a different payment.
		other := c.createBank("", true)
		c.mustStatus(c.do("POST", "/api/v1/payments", payBody(other, payee, ref), keyHdr(newKey())), 201)
	})

	t.Run("I4: 20 concurrent requests, same ref, different keys", func(t *testing.T) {
		ref := newRef()
		statuses := concurrent(t, 20, func(i int) (response, error) {
			return c.send("POST", "/api/v1/payments", payBody(payer, payee, ref), keyHdr(fmt.Sprintf("dupkey-%s-%d", ref, i)))
		})
		if statuses[201] != 1 || statuses[409] != 19 {
			t.Fatalf("status counts = %v, want 1x201 and 19x409", statuses)
		}
		if n := c.count(`SELECT count(*) FROM payments WHERE payer_bank_id=$1 AND external_ref=$2`, payer, ref); n != 1 {
			t.Fatalf("%d rows for one external_ref", n)
		}
		if n := c.count(`SELECT count(*) FROM idempotency_keys WHERE key LIKE $1`, "dupkey-"+ref+"-%"); n != 1 {
			t.Fatalf("I7: %d keys stored, want only the successful request's key", n)
		}
	})
}

func TestIdempotency(t *testing.T) {
	c := newAPI(t)
	payer, payee := c.bankPair()

	t.Run("I5: sequential replay returns the same payment", func(t *testing.T) {
		k, ref := newKey(), newRef()
		first := c.mustStatus(c.do("POST", "/api/v1/payments", payBody(payer, payee, ref), keyHdr(k)), 201)
		// Same request with different formatting: lower-case currency, spaces, other key order.
		raw := fmt.Sprintf(`{ "currency":"inr", "amount_minor":1000000, "priority":3, "payee_bank_id":"%s", "payer_bank_id":"%s", "external_ref":"  %s " }`,
			strings.ToUpper(payee), payer, ref)
		again := c.mustStatus(c.do("POST", "/api/v1/payments", raw, keyHdr(k)), 201)
		if again.str("id") != first.str("id") || again.Header.Get("Idempotency-Replayed") != "true" {
			t.Fatalf("replay id=%s header=%q, first id=%s", again.str("id"), again.Header.Get("Idempotency-Replayed"), first.str("id"))
		}
		if n := c.count(`SELECT count(*) FROM payments WHERE payer_bank_id=$1 AND external_ref=$2`, payer, ref); n != 1 {
			t.Fatalf("%d rows", n)
		}
	})

	t.Run("I5: 20 concurrent requests, same key and body", func(t *testing.T) {
		k, ref := newKey(), newRef()
		var mu sync.Mutex
		ids := map[string]int{}
		replays := 0
		statuses := concurrent(t, 20, func(int) (response, error) {
			r, err := c.send("POST", "/api/v1/payments", payBody(payer, payee, ref), keyHdr(k))
			if err == nil {
				mu.Lock()
				ids[r.str("id")]++
				if r.Header.Get("Idempotency-Replayed") == "true" {
					replays++
				}
				mu.Unlock()
			}
			return r, err
		})
		if statuses[201] != 20 || len(ids) != 1 || replays != 19 {
			t.Fatalf("statuses=%v distinct ids=%d replays=%d", statuses, len(ids), replays)
		}
		if n := c.count(`SELECT count(*) FROM payments WHERE payer_bank_id=$1 AND external_ref=$2`, payer, ref); n != 1 {
			t.Fatalf("%d rows", n)
		}
	})

	t.Run("I6: same key, different body is rejected", func(t *testing.T) {
		k, ref := newKey(), newRef()
		first := c.mustStatus(c.do("POST", "/api/v1/payments", payBody(payer, payee, ref), keyHdr(k)), 201)
		before := c.paymentsFor(payer)
		changed := payBody(payer, payee, ref)
		changed["amount_minor"] = 2_000_000
		r := c.do("POST", "/api/v1/payments", changed, keyHdr(k))
		if r.Status != 422 || r.errCode() != "idempotency_key_reused" {
			t.Fatalf("got %d %s", r.Status, r.Raw)
		}
		changed2 := payBody(payer, payee, newRef()) // different ref, same key
		if r := c.do("POST", "/api/v1/payments", changed2, keyHdr(k)); r.Status != 422 {
			t.Fatalf("different ref, same key: %d", r.Status)
		}
		if c.paymentsFor(payer) != before {
			t.Fatal("a payment was created")
		}
		orig := c.mustStatus(c.do("GET", "/api/v1/payments/"+first.str("id"), nil, nil), 200)
		if orig.Body["amount_minor"].(float64) != 1_000_000 {
			t.Fatalf("original changed: %s", orig.Raw)
		}
	})

	t.Run("I7: a failed request does not consume its key", func(t *testing.T) {
		ref := newRef()
		c.mustStatus(c.do("POST", "/api/v1/payments", payBody(payer, payee, ref), keyHdr(newKey())), 201)
		k := newKey()
		dup := c.do("POST", "/api/v1/payments", payBody(payer, payee, ref), keyHdr(k))
		if dup.Status != 409 || c.keyExists(k) {
			t.Fatalf("dup status %d, key stored=%v", dup.Status, c.keyExists(k))
		}
		fixed := c.mustStatus(c.do("POST", "/api/v1/payments", payBody(payer, payee, newRef()), keyHdr(k)), 201)
		if fixed.Header.Get("Idempotency-Replayed") != "" {
			t.Fatal("corrected request was treated as a replay")
		}
	})

	t.Run("replay still works after the deadline has passed", func(t *testing.T) {
		k := newKey()
		body := payBody(payer, payee, newRef())
		body["deadline_at"] = time.Now().Add(1500 * time.Millisecond).UTC().Format(time.RFC3339Nano)
		first := c.mustStatus(c.do("POST", "/api/v1/payments", body, keyHdr(k)), 201)
		time.Sleep(2 * time.Second)
		again := c.mustStatus(c.do("POST", "/api/v1/payments", body, keyHdr(k)), 201)
		if again.str("id") != first.str("id") || again.Header.Get("Idempotency-Replayed") != "true" {
			t.Fatalf("expected replay of %s, got %s", first.str("id"), again.Raw)
		}
	})
}

func TestTransitions(t *testing.T) {
	c := newAPI(t)
	ctx := context.Background()

	t.Run("I8: Go state machine equals DB graph for all 64 pairs", func(t *testing.T) {
		for _, from := range payment.AllStatuses {
			for _, to := range payment.AllStatuses {
				var dbAllows bool
				if err := c.pool.QueryRow(ctx, `SELECT payment_transition_allowed($1, $2)`, from, to).Scan(&dbAllows); err != nil {
					t.Fatal(err)
				}
				if goAllows := payment.CanTransition(from, to); goAllows != dbAllows {
					t.Errorf("%s -> %s: Go=%v DB=%v", from, to, goAllows, dbAllows)
				}
				if want := expectedAllowed(from, to); want != dbAllows {
					t.Errorf("%s -> %s: approved=%v DB=%v", from, to, want, dbAllows)
				}
			}
		}
	})

	t.Run("I11: status and history roll back together", func(t *testing.T) {
		payer, payee := c.bankPair()
		p := c.mustStatus(c.do("POST", "/api/v1/payments", payBody(payer, payee, newRef()), keyHdr(newKey())), 201)
		id := p.str("id")
		eventsBefore := len(c.history(id))

		tx, err := c.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		reason := "simulated failure after history write"
		if _, err := payment.Transition(ctx, tx, id, "QUEUED", "HELD", &reason, "TEST", "test"); err != nil {
			t.Fatal(err)
		}
		var inTx int
		_ = tx.QueryRow(ctx, `SELECT count(*) FROM audit_events WHERE entity_id = $1`, id).Scan(&inTx)
		if inTx != eventsBefore+1 {
			t.Fatalf("history row not written inside the transaction (%d)", inTx)
		}
		_ = tx.Rollback(ctx) // the "forced failure"

		got := c.mustStatus(c.do("GET", "/api/v1/payments/"+id, nil, nil), 200)
		if got.str("status") != "QUEUED" || len(c.history(id)) != eventsBefore {
			t.Fatalf("after rollback: status=%s events=%d (before %d)", got.str("status"), len(c.history(id)), eventsBefore)
		}
	})

	t.Run("I9: interleaved transactions, second change is stale", func(t *testing.T) {
		// Deterministic interleaving (the HTTP concurrency test may not hit the race):
		// tx1 and tx2 both read QUEUED; tx1 holds and commits; tx2's hold must fail.
		payer, payee := c.bankPair()
		id := c.mustStatus(c.do("POST", "/api/v1/payments", payBody(payer, payee, newRef()), keyHdr(newKey())), 201).str("id")
		tx1, _ := c.pool.Begin(ctx)
		tx2, _ := c.pool.Begin(ctx)
		defer tx1.Rollback(ctx)
		defer tx2.Rollback(ctx)
		p1, _ := payment.Get(ctx, tx1, id)
		p2, _ := payment.Get(ctx, tx2, id)
		if p1.Status != "QUEUED" || p2.Status != "QUEUED" {
			t.Fatalf("setup: %s %s", p1.Status, p2.Status)
		}
		r1, r2 := "first", "second"
		if _, err := payment.Transition(ctx, tx1, id, p1.Status, "HELD", &r1, "TEST", "test"); err != nil {
			t.Fatal(err)
		}
		if err := tx1.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		_, err := payment.Transition(ctx, tx2, id, p2.Status, "HELD", &r2, "TEST", "test")
		if err == nil || !strings.Contains(err.Error(), "stale_status") {
			t.Fatalf("second transition from a stale read: err = %v, want stale_status", err)
		}
		_ = tx2.Rollback(ctx)
		got := c.mustStatus(c.do("GET", "/api/v1/payments/"+id, nil, nil), 200)
		if got.Body["status_reason"] != "first" {
			t.Fatalf("second change overwrote the first: %s", got.Raw)
		}
	})

	t.Run("Transition rejects disallowed and stale changes", func(t *testing.T) {
		payer, payee := c.bankPair()
		id := c.mustStatus(c.do("POST", "/api/v1/payments", payBody(payer, payee, newRef()), keyHdr(newKey())), 201).str("id")
		tx, _ := c.pool.Begin(ctx)
		defer tx.Rollback(ctx)
		if _, err := payment.Transition(ctx, tx, id, "QUEUED", "RECEIVED", nil, "TEST", "test"); err == nil || !strings.Contains(err.Error(), "transition_not_allowed") {
			t.Errorf("QUEUED->RECEIVED: %v", err)
		}
		r := "x"
		if _, err := payment.Transition(ctx, tx, id, "HELD", "QUEUED", &r, "TEST", "test"); err == nil || !strings.Contains(err.Error(), "stale_status") {
			t.Errorf("wrong expected status: %v", err)
		}
	})
}

// concurrent runs fn n times in parallel, releasing all goroutines at once, and
// returns a count of HTTP statuses. Transport errors fail the test.
func concurrent(t *testing.T, n int, fn func(i int) (response, error)) map[int]int {
	t.Helper()
	var wg sync.WaitGroup
	var mu sync.Mutex
	start := make(chan struct{})
	counts := map[int]int{}
	var errs []error
	for i := range n {
		wg.Go(func() {
			<-start
			r, err := fn(i)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, err)
				return
			}
			counts[r.Status]++
		})
	}
	close(start)
	wg.Wait()
	if len(errs) > 0 {
		t.Fatalf("%d request errors, first: %v", len(errs), errs[0])
	}
	return counts
}
