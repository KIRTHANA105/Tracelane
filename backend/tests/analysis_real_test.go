package tests

// Phase 5 against the real Python service: the two sides agree on the
// contract, the numbers are right for a hand-made network, and every finding
// that leaves the Go API is labelled potential exposure (A7).
//
// Needs ANALYSIS_TEST_URL, e.g. after
//   docker run -d --rm --name clearset-analysis-test -p 127.0.0.1:8001:8000 clearset-analysis:dev

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/clearset/backend/internal/analysis"
)

const label = "POTENTIAL_EXPOSURE"

// checkLabels walks a response: whatever looks like a finding (it has a hop,
// or is a cycle or a cycle group) must carry the label. Returns how many do.
func checkLabels(t *testing.T, path string, v any, inCycles bool) int {
	n := 0
	switch x := v.(type) {
	case map[string]any:
		_, hop := x["hop"]
		_, banks := x["bank_ids"]
		if hop || (inCycles && banks) {
			if x["label"] != label {
				t.Errorf("%s: finding without label %s: %v", path, label, x)
			}
			n++
		}
		for k, c := range x {
			n += checkLabels(t, path, c, inCycles || k == "cycles")
		}
	case []any:
		for _, c := range x {
			n += checkLabels(t, path, c, inCycles)
		}
	}
	return n
}

var asOf = regexp.MustCompile(`"as_of":"[^"]+"`)

func TestAnalysisWithRealService(t *testing.T) {
	url := os.Getenv("ANALYSIS_TEST_URL")
	if url == "" {
		t.Skip("ANALYSIS_TEST_URL not set")
	}
	pool := migratedPool(t)
	c, _ := newAnalysisAPI(t, pool, url, nil)
	// A -> B -> C -> A, plus a second A -> B and a tail C -> D. Fresh banks, so
	// nothing else in the database is connected to them.
	a, _ := simBank(t, pool, 100)
	b, _ := simBank(t, pool, 0)
	cc, _ := simBank(t, pool, 50)
	d, _ := simBank(t, pool, 0)
	ab1 := queuedPayment(t, pool, a, b, 100)
	ab2 := queuedPayment(t, pool, a, b, 20)
	bc := queuedPayment(t, pool, b, cc, 80)
	ca := queuedPayment(t, pool, cc, a, 30)
	cd := queuedPayment(t, pool, cc, d, 40)
	setPaymentStatus(t, pool, bc, "DELAYED")
	setPaymentStatus(t, pool, cd, "HELD")
	before := dbChecksum(t, pool)
	get := func(path string) response {
		t.Helper()
		r := c.mustStatus(c.do("GET", "/api/v1/analysis/"+path, nil, nil), 200)
		if n := checkLabels(t, path, r.Body, false); n == 0 {
			t.Errorf("%s: no findings to check", path)
		}
		text := strings.ToLower(string(r.Raw))
		if !strings.Contains(r.str("disclaimer"), "Potential exposure only") || strings.Contains(text, "proven dependency") {
			t.Errorf("%s: wording", path)
		}
		dec := json.NewDecoder(bytes.NewReader(r.Raw))
		dec.UseNumber()
		for {
			tok, err := dec.Token()
			if err != nil {
				break
			}
			if n, ok := tok.(json.Number); ok {
				if _, err := n.Int64(); err != nil {
					t.Errorf("%s: %s is not an integer", path, n)
				}
			}
		}
		// Same data, same answer: only the time of the snapshot differs.
		again := c.mustStatus(c.do("GET", "/api/v1/analysis/"+path, nil, nil), 200)
		if !bytes.Equal(asOf.ReplaceAll(r.Raw, nil), asOf.ReplaceAll(again.Raw, nil)) {
			t.Errorf("%s: two calls differ", path)
		}
		return r
	}
	hops := func(list any) map[string]int {
		out := map[string]int{}
		for _, x := range list.([]any) {
			m := x.(map[string]any)
			id, ok := m["payment_id"].(string)
			if !ok {
				id = m["bank_id"].(string)
			}
			out[id] = int(m["hop"].(float64))
		}
		return out
	}
	same := func(what string, got, want any) {
		t.Helper()
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("%s = %v, want %v", what, got, want)
		}
	}

	// B -> C is late: C's payments (hop 1), then A's (hop 2).
	r := get("affected-payments?payment_id=" + bc)
	same("affected", hops(r.Body["affected_payments"]), map[string]int{ca: 1, cd: 1, ab1: 2, ab2: 2})
	same("affected banks", hops(r.Body["affected_banks"]), map[string]int{a: 1, d: 1, b: 2})
	same("affected total", r.Body["summary"].(map[string]any)["total_minor"], 190)
	r = get("affected-payments?max_depth=1&payment_id=" + bc)
	same("affected, depth 1", hops(r.Body["affected_payments"]), map[string]int{ca: 1, cd: 1})

	r = get("banks/" + cc + "/exposure")
	pos := r.Body["position"].(map[string]any)
	same("balance, out, in, shortfall without incoming", []any{pos["available_balance_minor"], pos["open_outgoing_minor"],
		pos["open_incoming_minor"], pos["shortfall_if_no_incoming_minor"]}, []int{50, 70, 80, 20})
	same("downstream", hops(r.Body["downstream"].(map[string]any)["payments"]), map[string]int{ca: 1, cd: 1, ab1: 2, ab2: 2, bc: 3})
	same("upstream", hops(r.Body["upstream"].(map[string]any)["payments"]), map[string]int{bc: 1, ab1: 2, ab2: 2, ca: 3})
	same("cycles through C", len(r.Body["cycles"].(map[string]any)["items"].([]any)), 1)

	r = get("network?status=SETTLED")
	ring := []string{a, b, cc}
	slices.Sort(ring)
	found := false
	for _, g := range r.Body["cycles"].(map[string]any)["groups"].([]any) {
		found = found || fmt.Sprint(g.(map[string]any)["bank_ids"]) == fmt.Sprint(ring)
	}
	if !found {
		t.Error("the cycle A -> B -> C -> A is not in the network's cycle groups")
	}
	want := slices.Clone(analysis.OpenStatuses)
	slices.Sort(want)
	same("open statuses agree on both sides", r.Body["open_statuses"], want)
	assertUnchanged(t, before, dbChecksum(t, pool))

	// Every starting status Go accepts, the service accepts too.
	for _, st := range []string{"QUEUED", "HELD", "DELAYED", "FAILED"} {
		p := queuedPayment(t, pool, d, a, 5)
		if st != "QUEUED" {
			setPaymentStatus(t, pool, p, st)
		}
		get("affected-payments?payment_id=" + p)
	}
}
