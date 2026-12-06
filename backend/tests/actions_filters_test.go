package tests

import (
	"fmt"
	"net/url"
	"slices"
	"sort"
	"testing"
	"time"
)

func (c *apiClient) newPayment(payer, payee string, mutate func(map[string]any)) response {
	c.t.Helper()
	body := payBody(payer, payee, newRef())
	if mutate != nil {
		mutate(body)
	}
	return c.mustStatus(c.do("POST", "/api/v1/payments", body, keyHdr(newKey())), 201)
}

func (c *apiClient) act(id, action, reason string) response {
	c.t.Helper()
	return c.do("POST", "/api/v1/payments/"+id+"/actions", map[string]any{"action": action, "reason": reason}, nil)
}

func TestPaymentActions(t *testing.T) {
	c := newAPI(t)
	payer, payee := c.bankPair()

	t.Run("HOLD, RELEASE, CANCEL with reasons and history", func(t *testing.T) {
		id := c.newPayment(payer, payee, nil).str("id")

		h := c.mustStatus(c.act(id, "hold", "  compliance check  "), 200)
		if h.str("status") != "HELD" || h.Body["status_reason"] != "compliance check" {
			t.Fatalf("HOLD: %s", h.Raw)
		}
		r := c.mustStatus(c.act(id, "RELEASE", "check passed"), 200)
		if r.str("status") != "QUEUED" {
			t.Fatalf("RELEASE: %s", r.Raw)
		}
		x := c.mustStatus(c.act(id, "CANCEL", "customer request"), 200)
		if x.str("status") != "REJECTED" || x.Body["status_reason"] != "customer request" {
			t.Fatalf("CANCEL: %s", x.Raw)
		}

		var steps []string
		for _, e := range c.history(id)[3:] { // after RECEIVED, VALIDATED, QUEUED
			steps = append(steps, fmt.Sprintf("%s>%s %s", e["from_status"], e["to_status"], e["trigger"]))
		}
		want := []string{
			"QUEUED>HELD OPERATOR_ACTION:HOLD",
			"HELD>QUEUED OPERATOR_ACTION:RELEASE",
			"QUEUED>REJECTED OPERATOR_ACTION:CANCEL",
		}
		if !slices.Equal(steps, want) {
			t.Fatalf("history = %v", steps)
		}

		// REJECTED is terminal.
		for _, a := range []string{"HOLD", "RELEASE", "CANCEL"} {
			if r := c.act(id, a, "again"); r.Status != 409 || r.errCode() != "transition_not_allowed" {
				t.Errorf("%s on REJECTED: %d %s", a, r.Status, r.Raw)
			}
		}
	})

	t.Run("actions unavailable in the current status are 409", func(t *testing.T) {
		id := c.newPayment(payer, payee, nil).str("id") // QUEUED
		if r := c.act(id, "RELEASE", "nothing held"); r.Status != 409 || r.errCode() != "transition_not_allowed" {
			t.Fatalf("RELEASE on QUEUED: %d %s", r.Status, r.Raw)
		}
	})

	t.Run("validation and 404", func(t *testing.T) {
		id := c.newPayment(payer, payee, nil).str("id")
		for name, body := range map[string]any{
			"unknown action": map[string]any{"action": "SETTLE", "reason": "x"},
			"no reason":      map[string]any{"action": "HOLD"},
			"blank reason":   map[string]any{"action": "HOLD", "reason": "   "},
			"long reason":    map[string]any{"action": "HOLD", "reason": string(make([]byte, 501))},
			"unknown field":  map[string]any{"action": "HOLD", "reason": "x", "to": "SETTLED"},
		} {
			if r := c.do("POST", "/api/v1/payments/"+id+"/actions", body, nil); r.Status != 400 {
				t.Errorf("%s: %d %s", name, r.Status, r.Raw)
			}
		}
		if r := c.act("00000000-0000-0000-0000-000000000000", "HOLD", "x"); r.Status != 404 {
			t.Errorf("unknown payment: %d", r.Status)
		}
		if got := c.mustStatus(c.do("GET", "/api/v1/payments/"+id, nil, nil), 200); got.str("status") != "QUEUED" {
			t.Errorf("rejected actions changed the payment: %s", got.Raw)
		}
	})

	t.Run("I9: concurrent HOLDs apply exactly once", func(t *testing.T) {
		id := c.newPayment(payer, payee, nil).str("id")
		statuses := concurrent(t, 10, func(i int) (response, error) {
			return c.send("POST", "/api/v1/payments/"+id+"/actions",
				map[string]any{"action": "HOLD", "reason": fmt.Sprintf("hold %d", i)}, nil)
		})
		if statuses[200] != 1 || statuses[409] != 9 {
			t.Fatalf("status counts = %v, want 1x200 and 9x409", statuses)
		}
		n := c.count(`SELECT count(*) FROM audit_events WHERE entity_id = $1 AND action = 'STATUS_CHANGED'
			AND before_json->>'status' = 'QUEUED' AND after_json->>'status' = 'HELD'`, id)
		if n != 1 {
			t.Fatalf("%d QUEUED->HELD history rows, want 1", n)
		}
	})
}

func idsOf(r response) []string {
	var out []string
	for _, d := range r.data() {
		out = append(out, d["id"].(string))
	}
	return out
}

func sameSet(a, b []string) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	sort.Strings(a)
	sort.Strings(b)
	return slices.Equal(a, b)
}

func TestPaymentFilters(t *testing.T) {
	c := newAPI(t)
	a, b := c.bankPair()
	third := c.createBank("", true)

	deadline := time.Now().Add(48 * time.Hour).UTC()
	p1 := c.newPayment(a, b, func(m map[string]any) { m["priority"] = 1; m["amount_minor"] = 100 })
	p2 := c.newPayment(a, b, func(m map[string]any) {
		m["priority"] = 5
		m["amount_minor"] = 50_000
		m["deadline_at"] = deadline.Format(time.RFC3339)
	})
	p3 := c.newPayment(b, a, func(m map[string]any) { m["priority"] = 3; m["amount_minor"] = 7_000 })
	p4 := c.newPayment(a, third, func(m map[string]any) { m["priority"] = 4; m["amount_minor"] = 900 })
	c.mustStatus(c.act(p4.str("id"), "HOLD", "check"), 200)
	ids := func(rs ...response) []string {
		var out []string
		for _, r := range rs {
			out = append(out, r.str("id"))
		}
		return out
	}
	scope := "bank_id=" + a // every payment above involves bank a

	cases := []struct {
		name  string
		query string
		want  []string
	}{
		{"bank either side", scope, ids(p1, p2, p3, p4)},
		{"payer", "payer_bank_id=" + a, ids(p1, p2, p4)},
		{"payee", "payee_bank_id=" + a, ids(p3)},
		{"payer and payee", "payer_bank_id=" + a + "&payee_bank_id=" + third, ids(p4)},
		{"status repeatable", scope + "&status=HELD&status=queued", ids(p1, p2, p3, p4)},
		{"status HELD", scope + "&status=HELD", ids(p4)},
		{"priority range", scope + "&priority_min=3&priority_max=4", ids(p3, p4)},
		{"amount range", scope + "&amount_min_minor=900&amount_max_minor=7000", ids(p3, p4)},
		{"external_ref", "external_ref=" + url.QueryEscape(p2.str("external_ref")), ids(p2)},
		{"deadline_before", scope + "&deadline_before=" + url.QueryEscape(deadline.Add(time.Minute).Format(time.RFC3339)), ids(p2)},
		{"created range", scope + "&created_from=" + url.QueryEscape(p2.str("created_at")) + "&created_to=" + url.QueryEscape(p4.str("created_at")), ids(p2, p3)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := c.mustStatus(c.do("GET", "/api/v1/payments?"+tc.query+"&limit=100", nil, nil), 200)
			if got := idsOf(r); !sameSet(got, tc.want) {
				t.Fatalf("got %v\nwant %v", got, tc.want)
			}
		})
	}

	t.Run("invalid filters are 400", func(t *testing.T) {
		for _, q := range []string{
			"status=PAID", "stauts=QUEUED", "bank_id=nope", "priority_min=0", "priority_min=5&priority_max=1",
			"amount_min_minor=1.5", "amount_min_minor=10&amount_max_minor=5", "created_from=yesterday",
			"created_from=2026-12-07T00:00:00Z&created_to=2026-12-06T00:00:00Z", "limit=101", "cursor=abc",
			"bank_id=" + a + "&bank_id=" + b,
		} {
			if r := c.do("GET", "/api/v1/payments?"+q, nil, nil); r.Status != 400 || r.errCode() != "validation_failed" {
				t.Errorf("?%s: %d %s", q, r.Status, r.Raw)
			}
		}
	})
}

func TestPaymentPagination(t *testing.T) {
	c := newAPI(t)
	payer, payee := c.bankPair()

	// I15: 25 payments, page size 10, 3 more inserted while paging.
	var original []string
	for range 25 {
		original = append(original, c.newPayment(payer, payee, nil).str("id"))
	}
	slices.Reverse(original) // newest first

	var seen []string
	var prev time.Time
	path := "/api/v1/payments?payer_bank_id=" + payer + "&limit=10"
	var inserted []string
	for page := 0; ; page++ {
		r := c.mustStatus(c.do("GET", path, nil, nil), 200)
		if r.Body["page"].(map[string]any)["limit"].(float64) != 10 {
			t.Fatalf("page.limit = %v", r.Body["page"])
		}
		for _, d := range r.data() {
			ts, _ := time.Parse(time.RFC3339Nano, d["created_at"].(string))
			if !prev.IsZero() && ts.After(prev) {
				t.Fatalf("not newest first")
			}
			prev = ts
			seen = append(seen, d["id"].(string))
		}
		if page == 0 {
			for range 3 {
				inserted = append(inserted, c.newPayment(payer, payee, nil).str("id"))
			}
		}
		if r.nextCursor() == "" {
			break
		}
		path = "/api/v1/payments?payer_bank_id=" + payer + "&limit=10&cursor=" + r.nextCursor()
		if page > 5 {
			t.Fatal("too many pages")
		}
	}
	if !slices.Equal(seen, original) {
		t.Fatalf("paged %d ids; want the original 25 exactly once in newest-first order\ngot  %v\nwant %v", len(seen), seen, original)
	}
	for _, id := range inserted {
		if slices.Contains(seen, id) {
			t.Fatalf("row inserted mid-paging (%s) appeared in later pages", id)
		}
	}

	t.Run("tampered cursor is 400", func(t *testing.T) {
		r := c.mustStatus(c.do("GET", "/api/v1/payments?payer_bank_id="+payer+"&limit=10", nil, nil), 200)
		bad := r.nextCursor()[:len(r.nextCursor())-3] + "AAA"
		if r := c.do("GET", "/api/v1/payments?limit=10&cursor="+bad, nil, nil); r.Status != 400 {
			t.Fatalf("tampered cursor: %d %s", r.Status, r.Raw)
		}
	})

	t.Run("empty result is [] with null next_cursor", func(t *testing.T) {
		lonely := c.createBank("", true)
		r := c.mustStatus(c.do("GET", "/api/v1/payments?bank_id="+lonely, nil, nil), 200)
		if string(r.Raw) != `{"data":[],"page":{"limit":50,"next_cursor":null}}`+"\n" {
			t.Fatalf("empty page = %s", r.Raw)
		}
	})
}
