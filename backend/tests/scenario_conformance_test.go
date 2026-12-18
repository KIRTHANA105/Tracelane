package tests

// S6: the simulator and the real settlement engine give the same answer.
//
// For 20 seeds and both strategies (FIFO, PRIORITY) the test builds a random network in a throwaway _test
// database, takes a snapshot, adds disruptions and analyzes the scenario through the API and the real Python
// service. It then copies the database twice (CREATE DATABASE ... TEMPLATE). Copy 1 gets one real batch
// (the baseline). Copy 2 gets the disruptions applied to the real system, one real batch (create, calculate,
// run) per slot the simulator ran. Nothing is compared to hard-coded values: the real run is the reference.
//
//	Disruption       applied to the real system as
//	---------------  ------------------------------------------------------------------------------------
//	payment delay    HOLD action before the slot 0 batch; RELEASE action before the batch of slot k
//	liquidity shock  POST /accounts/{id}/liquidity (WITHDRAW) before the slot 0 batch
//	bank outage      PATCH /banks/{id} to OFFLINE before slot 0; back to ACTIVE before the return slot
//	payment failure  payment.Transition (QUEUED or DELAYED -> FAILED), the same function the real code uses:
//	                 no API or operator action reaches FAILED, and the test does not write SQL for it
//	increased volume POST /payments, one per generated payment in index order, before the batch of its
//	                 arrival slot
//
// Compared: every settlement attempt (slot, pass, payment, result, reason), the final status of every payment
// (and the reason of those that were attempted and are still waiting or were rejected), and every bank's
// final balance. The slots the simulator ran are also computed here from the disruptions, independently.
// The test fails if the 20 seeds do not cover all five disruption types.
//
// What it cannot cover (and the simulator does not claim):
//   - lock timeouts, lock conflicts, other writers during a run, interrupted or FAILED runs;
//   - the generation of the extra payments itself: the test creates what the simulator generated (S4 checks
//     that generation is deterministic); real ids and timestamps differ;
//   - batches over 1,000 payments. A real batch holds at most 1,000 payments, a simulated slot takes every
//     waiting payment (up to the snapshot's 5,000). These runs keep every batch at 1,000 payments or fewer,
//     and larger simulated slots are NOT checked against the real executor;
//   - simulated time: slots are imitated by a sequence of batches; deadline flags and delays are not
//     executor behaviour;
//   - the affected list and the metrics (S10), and skipping quiet slots (a Python test);
//   - the reason on payments that are never attempted (held, delayed by a disruption and never released).

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/clearset/backend/internal/payment"
	"github.com/clearset/backend/internal/scenario"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	s6Seeds      = 20
	s6Horizon    = 6
	s6BatchLimit = 1000 // the real executor's batch size; every batch here must stay within it
)

type s6Run struct {
	SlotsRun []int `json:"slots_run"`
	Outcomes []struct {
		PaymentID string  `json:"payment_id"`
		Status    string  `json:"status"`
		Reason    *string `json:"reason"`
	} `json:"outcomes"`
	Attempts []struct {
		Slot      int     `json:"slot"`
		PassNo    int     `json:"pass_no"`
		PaymentID string  `json:"payment_id"`
		Result    string  `json:"result"`
		Reason    *string `json:"reason"`
	} `json:"attempts"`
	FinalBalances []struct {
		BankID    string `json:"bank_id"`
		Available int64  `json:"available_minor"`
	} `json:"final_balances"`
}

type s6Sim struct {
	Disruptions []scenario.Disruption `json:"disruptions"`
	Generated   []struct {
		PaymentID   string `json:"payment_id"`
		ExternalRef string `json:"external_ref"`
		Payer       string `json:"payer_bank_id"`
		Payee       string `json:"payee_bank_id"`
		Amount      int64  `json:"amount_minor"`
		Priority    int    `json:"priority"`
		ArrivalSlot int    `json:"arrival_slot"`
	} `json:"generated_payments"`
	Baseline  s6Run `json:"baseline"`
	Disrupted s6Run `json:"disrupted"`
}

type s6Network struct {
	banks, accounts []string
	funds           []int64
	payments        []string          // ids, in creation order
	statuses        []string          // seeded status of each payment
	refs            map[string]string // payment id -> external_ref (seeded and generated)
}

func s6Build(t *testing.T, pool *pgxpool.Pool, rng *rand.Rand, seed int) *s6Network {
	t.Helper()
	n := &s6Network{refs: map[string]string{}}
	for range 4 + rng.IntN(4) {
		fund := int64(800 + rng.IntN(3_500)) // tight enough that payments wait for liquidity
		b, a := simBank(t, pool, fund)
		n.banks, n.accounts, n.funds = append(n.banks, b), append(n.accounts, a), append(n.funds, fund)
	}
	base := time.Now().Add(-2 * time.Hour)
	for i := range 20 + rng.IntN(25) {
		payer := rng.IntN(len(n.banks))
		payee := (payer + 1 + rng.IntN(len(n.banks)-1)) % len(n.banks)
		status := "QUEUED"
		switch {
		case i%9 == 4:
			status = "DELAYED"
		case i%13 == 7:
			status = "HELD"
		}
		var deadline *time.Time
		if rng.IntN(2) == 0 {
			d := base.Add(time.Duration(1+rng.IntN(6)) * time.Hour)
			deadline = &d
		}
		ref := fmt.Sprintf("S6-%02d-%03d", seed, i)
		id := insertPayment(t, pool, ref, paySpec{Payer: n.banks[payer], Payee: n.banks[payee], Amount: int64(150 + rng.IntN(1_200)),
			Priority: 1 + rng.IntN(5), Deadline: deadline, CreatedAt: base.Add(time.Duration(i) * time.Second), Status: status})
		n.payments, n.statuses, n.refs[id] = append(n.payments, id), append(n.statuses, status), ref
	}
	return n
}

// s6Disruptions picks a valid set for the network: one of the five types is always present (by seed), each of
// the others with probability 2/5, and the targets are random.
func s6Disruptions(n *s6Network, rng *rand.Rand, seed int) []map[string]any {
	types := []string{"PAYMENT_DELAY", "PAYMENT_FAILURE", "LIQUIDITY_SHOCK", "BANK_OUTAGE", "INCREASED_VOLUME"}
	var waiting []string
	for i, s := range n.statuses {
		if s == "QUEUED" || s == "DELAYED" {
			waiting = append(waiting, n.payments[i])
		}
	}
	rng.Shuffle(len(waiting), func(i, j int) { waiting[i], waiting[j] = waiting[j], waiting[i] })
	var out []map[string]any
	for k, typ := range types {
		if k != seed%5 && rng.IntN(5) >= 2 {
			continue
		}
		switch typ {
		case "PAYMENT_DELAY":
			out = append(out, map[string]any{"type": typ, "payment_id": waiting[0], "delay_slots": 1 + rng.IntN(3)})
		case "PAYMENT_FAILURE":
			out = append(out, map[string]any{"type": typ, "payment_id": waiting[1]})
		case "LIQUIDITY_SHOCK":
			b := rng.IntN(len(n.banks))
			out = append(out, map[string]any{"type": typ, "bank_id": n.banks[b], "amount_minor": n.funds[b] * int64(30+rng.IntN(50)) / 100})
		case "BANK_OUTAGE":
			out = append(out, map[string]any{"type": typ, "bank_id": n.banks[rng.IntN(len(n.banks))], "duration_slots": 1 + rng.IntN(3)})
		case "INCREASED_VOLUME":
			out = append(out, map[string]any{"type": typ, "count": 3 + rng.IntN(6), "min_amount_minor": 200, "max_amount_minor": 900,
				"spread_slots": 1 + rng.IntN(3)})
		}
	}
	return out
}

// s6Slots computes, from the disruptions alone, the slots in which something happens (and so a batch runs).
func s6Slots(sim *s6Sim) []int {
	set := map[int]bool{0: true}
	for _, d := range sim.Disruptions {
		switch d.Type {
		case "BANK_OUTAGE":
			set[int(d.DurationSlots)] = true
		case "PAYMENT_DELAY":
			set[int(d.DelaySlots)] = true
		}
	}
	for _, g := range sim.Generated {
		set[g.ArrivalSlot] = true
	}
	var out []int
	for s := range set {
		if s < s6Horizon {
			out = append(out, s)
		}
	}
	slices.Sort(out)
	return out
}

// s6Batch runs one real batch of everything eligible. false: nothing was eligible, so no batch exists.
func s6Batch(t *testing.T, c *apiClient, strategy string) (string, bool) {
	t.Helper()
	r := c.createBatch(strategy, nil)
	if r.Status == 422 && r.errCode() == "no_eligible_payments" {
		return "", false
	}
	c.mustStatus(r, 201)
	id := r.str("id")
	if members := len(r.Body["members"].([]any)); members > s6BatchLimit {
		t.Fatalf("a batch of %d payments is outside what S6 checks (%d)", members, s6BatchLimit)
	}
	c.mustStatus(c.do("POST", "/api/v1/clearing/batches/"+id+"/calculate", nil, nil), 200)
	c.runBatch(id)
	var status string
	if err := c.pool.QueryRow(context.Background(), `SELECT status FROM settlement_batches WHERE id = $1`, id).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "COMPLETED" {
		t.Fatalf("batch %s ended %s, want COMPLETED", id, status)
	}
	return id, true
}

type s6Real struct {
	attempts []string          // slot|pass|ref|result|reason, in the order they were made
	status   map[string]string // external_ref -> final status
	reason   map[string]string // external_ref -> final status_reason
	balances map[string]int64  // bank id -> available balance
}

func s6Read(t *testing.T, pool *pgxpool.Pool, batchSlot map[string]int, banks []string) s6Real {
	t.Helper()
	ctx := context.Background()
	out := s6Real{status: map[string]string{}, reason: map[string]string{}, balances: map[string]int64{}}
	rows, err := pool.Query(ctx, `SELECT a.batch_id::text, a.pass_no, p.external_ref, a.result, COALESCE(a.reason, '')
		FROM settlement_attempts a JOIN payments p ON p.id = a.payment_id ORDER BY a.seq`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var batch, ref, result, reason string
		var pass int
		if err := rows.Scan(&batch, &pass, &ref, &result, &reason); err != nil {
			t.Fatal(err)
		}
		out.attempts = append(out.attempts, fmt.Sprintf("slot %d|pass %d|%s|%s|%s", batchSlot[batch], pass, ref, result, reason))
	}
	rows.Close()
	if rows, err = pool.Query(ctx, `SELECT external_ref, status, COALESCE(status_reason, '') FROM payments`); err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var ref, status, reason string
		if err := rows.Scan(&ref, &status, &reason); err != nil {
			t.Fatal(err)
		}
		out.status[ref], out.reason[ref] = status, reason
	}
	rows.Close()
	if rows, err = pool.Query(ctx, `SELECT bank_id::text, sum(available_balance)::bigint FROM accounts WHERE bank_id = ANY($1::uuid[]) GROUP BY bank_id`, banks); err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var bank string
		var v int64
		if err := rows.Scan(&bank, &v); err != nil {
			t.Fatal(err)
		}
		out.balances[bank] = v
	}
	rows.Close()
	return out
}

// s6Compare reports every difference between what the simulator predicted and what the real system did.
func s6Compare(t *testing.T, label string, run s6Run, refs map[string]string, real s6Real, banks []string) {
	t.Helper()
	var want []string
	for _, a := range run.Attempts {
		reason := ""
		if a.Reason != nil {
			reason = *a.Reason
		}
		want = append(want, fmt.Sprintf("slot %d|pass %d|%s|%s|%s", a.Slot, a.PassNo, refs[a.PaymentID], a.Result, reason))
	}
	if !slices.Equal(want, real.attempts) {
		n := min(len(want), len(real.attempts))
		i := 0
		for i < n && want[i] == real.attempts[i] {
			i++
		}
		var sim, act string
		if i < len(want) {
			sim = want[i]
		}
		if i < len(real.attempts) {
			act = real.attempts[i]
		}
		t.Errorf("%s: attempts differ (simulator %d, real %d); first difference at #%d:\n  simulator: %s\n  real:      %s",
			label, len(want), len(real.attempts), i+1, sim, act)
	}
	for _, o := range run.Outcomes {
		ref := refs[o.PaymentID]
		if got := real.status[ref]; got != o.Status {
			t.Errorf("%s: %s ends %s in the real system, %s in the simulator", label, ref, got, o.Status)
			continue
		}
		// The reason is compared where both sides have one that came from an attempt or from creation.
		if (o.Status == "DELAYED" || o.Status == "REJECTED") && o.Reason != nil && *o.Reason != real.reason[ref] {
			t.Errorf("%s: %s reason: simulator %q, real %q", label, ref, *o.Reason, real.reason[ref])
		}
	}
	// The snapshot holds no HELD payment (they are not part of the simulation): all the others must be there.
	known := map[string]bool{}
	for _, o := range run.Outcomes {
		known[refs[o.PaymentID]] = true
	}
	for ref, status := range real.status {
		if !known[ref] && status != "HELD" {
			t.Errorf("%s: %s is %s in the real system and missing from the simulation", label, ref, status)
		}
	}
	for _, b := range run.FinalBalances {
		if real.balances[b.BankID] != b.Available {
			t.Errorf("%s: bank %s balance: simulator %d, real %d", label, b.BankID, b.Available, real.balances[b.BankID])
		}
	}
	_ = banks
}

// s6Apply plays the disruptions on the real system, slot by slot, and returns batch id -> slot.
func s6Apply(t *testing.T, c *apiClient, n *s6Network, sim *s6Sim, strategy string) map[string]int {
	t.Helper()
	ctx := context.Background()
	acct := map[string]string{}
	for i, b := range n.banks {
		acct[b] = n.accounts[i]
	}
	outageBack := map[int][]string{}
	release := map[int][]string{}
	var failed []string
	for _, d := range sim.Disruptions {
		switch d.Type {
		case "LIQUIDITY_SHOCK":
			c.mustStatus(c.do("POST", "/api/v1/accounts/"+acct[d.BankID]+"/liquidity",
				map[string]any{"direction": "WITHDRAW", "amount_minor": d.AmountMinor, "reason": "S6 liquidity shock"}, keyHdr(newKey())), 201)
		case "BANK_OUTAGE":
			c.mustStatus(c.do("PATCH", "/api/v1/banks/"+d.BankID, map[string]any{"status": "OFFLINE"}, nil), 200)
			outageBack[int(d.DurationSlots)] = append(outageBack[int(d.DurationSlots)], d.BankID)
		case "PAYMENT_DELAY":
			c.mustStatus(c.do("POST", "/api/v1/payments/"+d.PaymentID+"/actions", map[string]any{"action": "HOLD", "reason": "S6 delay"}, nil), 200)
			release[int(d.DelaySlots)] = append(release[int(d.DelaySlots)], d.PaymentID)
		case "PAYMENT_FAILURE":
			failed = append(failed, d.PaymentID)
		}
	}
	for _, id := range failed { // the executor's own transition function, in its own transaction
		var from string
		if err := c.pool.QueryRow(ctx, `SELECT status FROM payments WHERE id = $1`, id).Scan(&from); err != nil {
			t.Fatal(err)
		}
		tx, err := c.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		reason := "S6 payment failure"
		if _, err := payment.Transition(ctx, tx, id, from, payment.StatusFailed, &reason, payment.TriggerOperatorAction, "s6-conformance"); err != nil {
			t.Fatalf("payment.Transition %s -> FAILED: %v", from, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}

	batchSlot := map[string]int{}
	attemptsInSlot := map[int]int{}
	for _, a := range sim.Disrupted.Attempts {
		attemptsInSlot[a.Slot]++
	}
	for _, slot := range s6Slots(sim) {
		for _, b := range outageBack[slot] {
			c.mustStatus(c.do("PATCH", "/api/v1/banks/"+b, map[string]any{"status": "ACTIVE"}, nil), 200)
		}
		for _, id := range release[slot] {
			c.mustStatus(c.do("POST", "/api/v1/payments/"+id+"/actions", map[string]any{"action": "RELEASE", "reason": "S6 release"}, nil), 200)
		}
		for _, g := range sim.Generated {
			if g.ArrivalSlot != slot {
				continue
			}
			r := c.do("POST", "/api/v1/payments", map[string]any{"external_ref": g.ExternalRef, "payer_bank_id": g.Payer, "payee_bank_id": g.Payee,
				"amount_minor": g.Amount, "currency": "INR", "priority": g.Priority}, keyHdr(newKey()))
			if r.Status != 201 && r.Status != 422 { // a payment to or from an offline bank is stored as REJECTED
				c.mustStatus(r, 201)
			}
		}
		id, ran := s6Batch(t, c, strategy)
		if !ran {
			if attemptsInSlot[slot] != 0 {
				t.Fatalf("slot %d: the simulator made %d attempts but nothing is eligible in the real system", slot, attemptsInSlot[slot])
			}
			continue
		}
		batchSlot[id] = slot
	}
	return batchSlot
}

func TestS6SimulatorMatchesTheRealExecutor(t *testing.T) {
	url := realAnalysisURL(t)
	covered := map[string]bool{}
	for seed := range s6Seeds {
		for _, strategy := range []string{"FIFO", "PRIORITY"} {
			t.Run(fmt.Sprintf("seed %02d %s", seed, strategy), func(t *testing.T) {
				rng := rand.New(rand.NewPCG(uint64(seed)+1, 6))
				template, pool := freshDB(t)
				net := s6Build(t, pool, rng, seed)
				api := newScenarioAPIOn(t, pool, url, scenario.Limits{})
				id := api.mustStatus(api.createScenario(fmt.Sprintf("S6 %d", seed), int64(seed), map[string]any{"horizon_slots": s6Horizon}), 201).str("id")
				for _, d := range s6Disruptions(net, rng, seed) {
					api.mustStatus(api.addDisruption(id, d), 201)
				}
				r := api.mustStatus(api.analyze(id, strategy), 201)
				var sim s6Sim
				if err := json.Unmarshal(simulationOf(t, r), &sim); err != nil {
					t.Fatal(err)
				}
				for _, g := range sim.Generated {
					net.refs[g.PaymentID] = g.ExternalRef
					if len(g.ExternalRef) > 100 {
						t.Fatalf("generated reference too long: %s", g.ExternalRef)
					}
				}
				for _, d := range sim.Disruptions {
					covered[d.Type] = true
				}
				if want := s6Slots(&sim); !slices.Equal(want, sim.Disrupted.SlotsRun) {
					t.Fatalf("slots: computed from the disruptions %v, simulator ran %v", want, sim.Disrupted.SlotsRun)
				}

				// Two copies of the same database: the template must have no open connections.
				pool.Close()
				_, p1 := copyDB(t, template)
				_, p2 := copyDB(t, template)
				c1 := newScenarioAPIOn(t, p1, url, scenario.Limits{})
				c2 := newScenarioAPIOn(t, p2, url, scenario.Limits{})

				// Baseline: one batch of everything eligible.
				b1, ran := s6Batch(t, c1, strategy)
				if !ran {
					t.Fatal("no eligible payment in the baseline: the seed proves nothing")
				}
				s6Compare(t, "baseline", sim.Baseline, net.refs, s6Read(t, p1, map[string]int{b1: 0}, net.banks), net.banks)

				// Disrupted: the events, then a batch per slot.
				slots := s6Apply(t, c2, net, &sim, strategy)
				s6Compare(t, "disrupted", sim.Disrupted, net.refs, s6Read(t, p2, slots, net.banks), net.banks)
			})
		}
	}
	for _, typ := range []string{"PAYMENT_DELAY", "LIQUIDITY_SHOCK", "BANK_OUTAGE", "PAYMENT_FAILURE", "INCREASED_VOLUME"} {
		if !covered[typ] {
			t.Errorf("no seed exercised %s: S6 does not cover every disruption type", typ)
		}
	}
	t.Logf("covered: %s", strings.Join(slices.Sorted(func(yield func(string) bool) {
		for k := range covered {
			if !yield(k) {
				return
			}
		}
	}), ", "))
}
