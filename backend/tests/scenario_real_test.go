package tests

// Phase 6, Stop B, against the real Python simulator: S1 (baseline data never changes), S2 (consistent
// snapshots), S5 (replay reproduces the saved result), S11 under real races, and the disruption checks that
// need a real snapshot. Needs ANALYSIS_TEST_URL (see analysis_real_test.go); S2 uses a stub and always runs.

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/clearset/backend/internal/analysis"
	"github.com/clearset/backend/internal/scenario"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ---------- S1: a scenario never changes baseline data ----------

func TestS1ScenariosNeverChangeBaselineData(t *testing.T) {
	url := realAnalysisURL(t)
	c := newScenarioAPI(t, url, scenario.Limits{})
	banks, payments := smallNetwork(t, c.pool, 8, 40)
	var shocked string // a bank with a balance to shock
	var balance int64
	if err := c.pool.QueryRow(context.Background(), `SELECT bank_id, available_balance FROM accounts WHERE kind = 'PARTICIPANT' AND bank_id = $1`, banks[3]).Scan(&shocked, &balance); err != nil {
		t.Fatal(err)
	}
	disruptions := map[string]map[string]any{
		"PAYMENT_DELAY":    {"type": "PAYMENT_DELAY", "payment_id": payments[0], "delay_slots": 2},
		"LIQUIDITY_SHOCK":  {"type": "LIQUIDITY_SHOCK", "bank_id": shocked, "amount_minor": balance / 2},
		"BANK_OUTAGE":      {"type": "BANK_OUTAGE", "bank_id": banks[1], "duration_slots": 2},
		"PAYMENT_FAILURE":  {"type": "PAYMENT_FAILURE", "payment_id": payments[1]},
		"INCREASED_VOLUME": {"type": "INCREASED_VOLUME", "count": 10, "min_amount_minor": 100, "max_amount_minor": 900, "spread_slots": 3},
	}
	for _, name := range []string{"PAYMENT_DELAY", "LIQUIDITY_SHOCK", "BANK_OUTAGE", "PAYMENT_FAILURE", "INCREASED_VOLUME"} {
		t.Run(name, func(t *testing.T) {
			before := dbChecksum(t, c.pool)
			id, _ := c.newScenario("S1 "+name, 3)
			c.mustStatus(c.addDisruption(id, disruptions[name]), 201)
			first := c.mustStatus(c.analyze(id, "FIFO"), 201)
			c.mustStatus(c.analyze(id, "FIFO"), 200) // replay
			c.mustStatus(c.analyze(id, "PRIORITY"), 201)
			c.mustStatus(c.do("GET", "/api/v1/scenarios/"+id+"?strategy=PRIORITY", nil, nil), 200)
			after := dbChecksum(t, c.pool)

			changed := map[string]bool{}
			for tb, sum := range before {
				if after[tb] != sum {
					changed[tb] = true
				}
				if !scenarioTables[tb] && after[tb] != sum {
					t.Errorf("baseline table %s changed: %s -> %s", tb, sum, after[tb])
				}
			}
			for tb := range scenarioTables {
				if !changed[tb] {
					t.Errorf("table %s did not change: the test would prove nothing", tb) // each one is written to
				}
			}
			// The simulation really did something (so "unchanged" is not because nothing ran).
			var res struct {
				Disrupted struct {
					Metrics struct {
						Failed int `json:"failed_count"`
					} `json:"metrics"`
				} `json:"disrupted"`
				Generated []json.RawMessage `json:"generated_payments"`
			}
			if err := json.Unmarshal(simulationOf(t, first), &res); err != nil {
				t.Fatal(err)
			}
			if name == "PAYMENT_FAILURE" && res.Disrupted.Metrics.Failed != 1 || name == "INCREASED_VOLUME" && len(res.Generated) != 10 {
				t.Errorf("simulation: %d failed, %d generated", res.Disrupted.Metrics.Failed, len(res.Generated))
			}
		})
	}
	// SIMFUND, ledger and payments in particular:
	for _, q := range []string{`SELECT count(*) FROM ledger_transactions WHERE transaction_type <> 'LIQUIDITY_ADJUSTMENT'`,
		`SELECT count(*) FROM settlement_attempts`, `SELECT count(*) FROM settlement_batches`, `SELECT count(*) FROM payments WHERE status = 'SETTLED'`} {
		if n := rowCount(t, c.pool, q); n != 0 {
			t.Errorf("%s = %d: a scenario settled something", q, n)
		}
	}
}

// ---------- S2: snapshots are consistent while batches settle ----------

func TestS2SnapshotsAreConsistentWhileBatchesSettle(t *testing.T) {
	stub := newSimStub(t)
	c := newScenarioAPI(t, stub.srv.URL, scenario.Limits{})
	ctx := context.Background()
	const banks, perBatch, fund = 6, 40, 100_000
	var bankIDs []string
	for range banks {
		b, _ := simBank(t, c.pool, fund)
		bankIDs = append(bankIDs, b)
	}
	type pay struct {
		payer, payee string
		amount       int64
	}
	all := map[string]pay{}
	var batches []string
	for n := range 2 { // two batches run at once (the run limit)
		var members []string
		for i := range perBatch {
			payer, payee, amount := bankIDs[(i+n)%banks], bankIDs[(i+n+1+i%3)%banks], int64(100+i)
			p := queuedPayment(t, c.pool, payer, payee, amount)
			all[p], members = pay{payer, payee, amount}, append(members, p)
		}
		batches = append(batches, c.calculatedBatchOf(members...))
	}

	// check reads one stored snapshot and tests it against what must hold at ONE instant: a payment missing from
	// the snapshot (it was QUEUED when the batch was created, and open payments are all in) has settled, so
	// its money has moved; a payment still in it has not. A torn read would break this for some bank.
	check := func(snapshotID string) (inSnapshot int, err error) {
		var content []byte
		if err := c.pool.QueryRow(ctx, `SELECT content FROM snapshots WHERE id = $1`, snapshotID).Scan(&content); err != nil {
			return 0, err
		}
		var s analysis.Snapshot
		if err := json.Unmarshal(content, &s); err != nil {
			return 0, err
		}
		open := map[string]bool{}
		for _, p := range s.Payments {
			open[p.ID] = true
		}
		want := map[string]int64{}
		for _, b := range bankIDs {
			want[b] = fund
		}
		total := int64(0)
		for id, p := range all {
			if !open[id] {
				want[p.payer] -= p.amount
				want[p.payee] += p.amount
			}
		}
		for _, b := range s.Balances {
			total += b.AvailableMinor
			if w, ok := want[b.BankID]; ok && b.AvailableMinor != w {
				return 0, fmt.Errorf("bank %s: balance %d, but the payments missing from the snapshot give %d", b.BankID, b.AvailableMinor, w)
			}
		}
		if total != banks*fund {
			return 0, fmt.Errorf("balances sum to %d, want %d", total, banks*fund)
		}
		return len(open), nil
	}

	for _, b := range batches {
		c.mustStatus(c.do("POST", "/api/v1/settlement/batches/"+b+"/run", nil, nil), 202)
	}
	instants, snapshots := map[int]bool{}, 0
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); {
		_, snapshotID := c.newScenario(fmt.Sprintf("S2 %d", snapshots), 1)
		n, err := check(snapshotID)
		if err != nil {
			t.Errorf("snapshot %d: %v", snapshots, err)
			break
		}
		snapshots++
		instants[n] = true
		if n == 0 {
			break
		}
	}
	for _, b := range batches {
		if st := c.waitForBatch(b); st != "COMPLETED" {
			t.Errorf("batch %s", st)
		}
	}
	t.Logf("%d snapshots taken while 2 batches settled, %d different numbers of open payments seen", snapshots, len(instants))
	if !t.Failed() && len(instants) < 4 {
		t.Errorf("only %d instants seen: the snapshots did not overlap the runs", len(instants))
	}
}

// ---------- S5: replay reproduces the saved result ----------

func TestS5ReplayReproducesTheSavedResult(t *testing.T) {
	url := realAnalysisURL(t)
	c := newScenarioAPI(t, url, scenario.Limits{})
	banks, payments := smallNetwork(t, c.pool, 8, 40)
	id, snapshotID := c.newScenario("S5", 11)
	for _, d := range []map[string]any{
		{"type": "PAYMENT_DELAY", "payment_id": payments[0], "delay_slots": 2},
		{"type": "LIQUIDITY_SHOCK", "bank_id": banks[2], "amount_minor": 500},
		{"type": "BANK_OUTAGE", "bank_id": banks[4], "duration_slots": 3},
		{"type": "PAYMENT_FAILURE", "payment_id": payments[1]},
		{"type": "INCREASED_VOLUME", "count": 15, "min_amount_minor": 100, "max_amount_minor": 1_500, "spread_slots": 4},
	} {
		c.mustStatus(c.addDisruption(id, d), 201)
	}

	type saved struct {
		hash, resultID string
		sim            json.RawMessage
	}
	analyzeOnce := func(api *apiClient, scenarioID, strategy string, want int) saved {
		t.Helper()
		r := api.mustStatus(api.analyze(scenarioID, strategy), want)
		sim := simulationOf(t, r)
		if sha256Hex(sim) != r.str("result_hash") {
			t.Errorf("the hash does not match the bytes of the simulation")
		}
		return saved{r.str("result_hash"), r.str("result_id"), sim}
	}
	for si, strategy := range []string{"FIFO", "PRIORITY"} {
		t.Run(strategy, func(t *testing.T) {
			first := analyzeOnce(c, id, strategy, 201)
			again := analyzeOnce(c, id, strategy, 200)
			if again.hash != first.hash || again.resultID != first.resultID || string(again.sim) != string(first.sim) {
				t.Errorf("replay differs: %s vs %s", again.hash, first.hash)
			}
			r := c.mustStatus(c.analyze(id, strategy), 200)
			if rp := r.Body["replay"].(map[string]any); rp["matches"] != true || r.Body["saved"] != false {
				t.Errorf("replay: %s", rp)
			}
			get := c.mustStatus(c.do("GET", "/api/v1/scenarios/"+id+"?strategy="+strategy, nil, nil), 200)
			if string(simulationOf(t, get)) != string(first.sim) {
				t.Error("GET returns other bytes than the first analysis")
			}
			if n := rowCount(t, c.pool, `SELECT count(*) FROM scenario_results WHERE scenario_id = $1 AND strategy = $2`, id, strategy); n != 1 {
				t.Errorf("%d result rows after two replays, want 1", n)
			}
			if n := rowCount(t, c.pool, `SELECT count(*) FROM audit_events WHERE entity_id = $1 AND action = 'SCENARIO_REPLAYED' AND after_json->>'strategy' = $2`, id, strategy); n != 2 {
				t.Errorf("%d replay events, want 2", n)
			}

			// The baseline changes: payments settle, a bank is paused, money is added, a payment arrives.
			var open []string
			for i := 2 + si*16; i < len(payments) && len(open) < 10; i++ { // each strategy settles its own payments
				if i%7 != 5 { // every seventh payment is HELD: not eligible for a batch
					open = append(open, payments[i])
				}
			}
			batch := c.calculatedBatchOf(open...)
			c.runBatch(batch)
			if _, err := c.pool.Exec(context.Background(), `UPDATE banks SET status = 'PAUSED' WHERE id = $1`, banks[5]); err != nil {
				t.Fatal(err)
			}
			_, acc := simBank(t, c.pool, 10_000)
			topUp(t, c.pool, acc, 1)
			queuedPayment(t, c.pool, banks[0], banks[1], 77)
			changed := c.mustStatus(c.createScenario("after the change", 11, nil), 201)
			if changed.Body["snapshot"].(map[string]any)["sha256"] == c.mustStatus(c.do("GET", "/api/v1/scenarios/"+id, nil, nil), 200).Body["snapshot"].(map[string]any)["sha256"] {
				t.Fatal("the baseline did not change: the test proves nothing")
			}
			after := analyzeOnce(c, id, strategy, 200)
			if after.hash != first.hash || string(after.sim) != string(first.sim) {
				t.Errorf("replay after the baseline changed: %s vs %s", after.hash, first.hash)
			}

			// "A restart": a new router, handler and analysis client on a new connection pool.
			fresh, err := pgxpool.New(context.Background(), dsnOf(t, c.pool))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(fresh.Close)
			restarted := newScenarioAPIOn(t, fresh, url, scenario.Limits{})
			afterRestart := analyzeOnce(restarted, id, strategy, 200)
			if afterRestart.hash != first.hash || string(afterRestart.sim) != string(first.sim) {
				t.Errorf("replay after a restart: %s vs %s", afterRestart.hash, first.hash)
			}
		})
	}

	// The same snapshot, reused by a new scenario with the same disruptions and seed, gives the same hash:
	// the result depends on snapshot, config and seed only, not on the scenario's id or when it ran.
	twin := c.mustStatus(c.createScenario("S5 twin", 11, map[string]any{"base_snapshot_id": snapshotID}), 201).str("id")
	var dis []map[string]any
	for _, d := range c.mustStatus(c.do("GET", "/api/v1/scenarios/"+id, nil, nil), 200).Body["disruptions"].([]any) {
		dis = append(dis, d.(map[string]any))
	}
	slices.Reverse(dis) // the order they are added in does not matter either
	for _, d := range dis {
		c.mustStatus(c.addDisruption(twin, d), 201)
	}
	want := c.mustStatus(c.do("GET", "/api/v1/scenarios/"+id, nil, nil), 200)
	got := analyzeOnce(c, twin, "FIFO", 201)
	var fifoHash string
	for _, r := range want.Body["results"].([]any) {
		if m := r.(map[string]any); m["strategy"] == "FIFO" {
			fifoHash = m["result_hash"].(string)
		}
	}
	if got.hash != fifoHash {
		t.Errorf("a twin scenario gives %s, the original %s", got.hash, fifoHash)
	}
}

// dsnOf returns the connection string of the database a pool is connected to.
func dsnOf(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	var name string
	if err := pool.QueryRow(context.Background(), `SELECT current_database()`).Scan(&name); err != nil {
		t.Fatal(err)
	}
	return dsnFor(t, name)
}

// ---------- S11 under real races ----------

// Whatever the order of an analysis and a disruption that overlap, a saved result describes the config the
// scenario ends up with. (The orders themselves are forced, one by one, in scenario_config_test.go.)
func TestS11RealRacesNeverSaveAResultOfAnotherConfig(t *testing.T) {
	url := realAnalysisURL(t)
	c := newScenarioAPI(t, url, scenario.Limits{})
	_, payments := smallNetwork(t, c.pool, 6, 30)
	var notHeld []string // HELD payments (i%7 == 5) cannot be failed, so the races use the others
	for i, p := range payments {
		if i%7 != 5 {
			notHeld = append(notHeld, p)
		}
	}
	var outcomes sync.Map
	for i := range 12 {
		id, _ := c.newScenario(fmt.Sprintf("race %d", i), int64(i))
		var analysis, disruption response
		var wg sync.WaitGroup
		start := make(chan struct{})
		wg.Go(func() {
			<-start
			analysis, _ = c.send("POST", "/api/v1/scenarios/"+id+"/analyze", map[string]any{"strategy": "FIFO"}, nil)
		})
		wg.Go(func() {
			<-start
			disruption, _ = c.send("POST", "/api/v1/scenarios/"+id+"/disruptions", map[string]any{"type": "PAYMENT_FAILURE", "payment_id": notHeld[i]}, nil)
		})
		close(start)
		wg.Wait()
		outcomes.Store(fmt.Sprintf("analysis %d %s / disruption %d %s", analysis.Status, analysis.errCode(), disruption.Status, disruption.errCode()), true)

		okAnalysis := analysis.Status == 201 || analysis.Status == 409 && analysis.errCode() == "scenario_config_changed"
		okDisruption := disruption.Status == 201 || disruption.Status == 409 && disruption.errCode() == "scenario_locked"
		if !okAnalysis || !okDisruption {
			t.Errorf("race %d: analysis %d %s, disruption %d %s", i, analysis.Status, analysis.Raw, disruption.Status, disruption.Raw)
			continue
		}
		cfg := c.mustStatus(c.do("GET", "/api/v1/scenarios/"+id, nil, nil), 200)
		stored := len(cfg.Body["disruptions"].([]any))
		if stored != map[bool]int{true: 1, false: 0}[disruption.Status == 201] {
			t.Errorf("race %d: %d disruptions stored after status %d", i, stored, disruption.Status)
		}
		if analysis.Status == 201 {
			var sim struct {
				Disruptions []json.RawMessage `json:"disruptions"`
			}
			if err := json.Unmarshal(simulationOf(t, analysis), &sim); err != nil {
				t.Fatal(err)
			}
			if len(sim.Disruptions) != stored {
				t.Errorf("race %d: the saved result has %d disruptions, the scenario %d", i, len(sim.Disruptions), stored)
			}
		} else if n := rowCount(t, c.pool, `SELECT count(*) FROM scenario_results WHERE scenario_id = $1`, id); n != 0 {
			t.Errorf("race %d: a refused analysis saved %d results", i, n)
		}
		// And in the database: the hash of the config at the time of every result is the config's hash now.
		if n := rowCount(t, c.pool, `SELECT count(*) FROM scenario_results r JOIN scenarios s ON s.id = r.scenario_id
			WHERE r.scenario_id = $1 AND r.config_sha256 <> scenario_config_sha256(s.disruption_config)`, id); n != 0 {
			t.Errorf("race %d: %d results belong to another config", i, n)
		}
	}
	outcomes.Range(func(k, _ any) bool { t.Logf("seen: %s", k); return true })
}

// ---------- disruption checks that need a real snapshot ----------

func TestDisruptionsAreCheckedAgainstTheSnapshot(t *testing.T) {
	url := realAnalysisURL(t)
	c := newScenarioAPI(t, url, scenario.Limits{})
	banks, payments := smallNetwork(t, c.pool, 5, 14)
	// payments[3] is DELAYED, payments[5] is HELD (see smallNetwork); a paused bank cannot have an outage.
	if _, err := c.pool.Exec(context.Background(), `UPDATE banks SET status = 'PAUSED' WHERE id = $1`, banks[4]); err != nil {
		t.Fatal(err)
	}
	var balance int64
	if err := c.pool.QueryRow(context.Background(), `SELECT available_balance FROM accounts WHERE bank_id = $1`, banks[0]).Scan(&balance); err != nil {
		t.Fatal(err)
	}
	unknown := "00000000-0000-0000-0000-00000000dead"
	id := c.mustStatus(c.createScenario("checks", 5, map[string]any{"horizon_slots": 4}), 201).str("id")
	cases := []struct {
		name string
		body map[string]any
		code string
	}{
		{"payment not in the snapshot", map[string]any{"type": "PAYMENT_FAILURE", "payment_id": unknown}, "payment_not_in_snapshot"},
		{"a HELD payment cannot be failed", map[string]any{"type": "PAYMENT_FAILURE", "payment_id": payments[5]}, "payment_not_disruptable"},
		{"a HELD payment cannot be delayed", map[string]any{"type": "PAYMENT_DELAY", "payment_id": payments[5], "delay_slots": 1}, "payment_not_disruptable"},
		{"delay as long as the horizon", map[string]any{"type": "PAYMENT_DELAY", "payment_id": payments[0], "delay_slots": 4}, "delay_beyond_horizon"},
		{"shock over the balance", map[string]any{"type": "LIQUIDITY_SHOCK", "bank_id": banks[0], "amount_minor": balance + 1}, "shock_exceeds_balance"},
		{"bank not in the snapshot", map[string]any{"type": "LIQUIDITY_SHOCK", "bank_id": unknown, "amount_minor": 1}, "bank_not_in_snapshot"},
		{"outage of a paused bank", map[string]any{"type": "BANK_OUTAGE", "bank_id": banks[4], "duration_slots": 1}, "bank_not_active"},
		{"outage longer than the horizon", map[string]any{"type": "BANK_OUTAGE", "bank_id": banks[1], "duration_slots": 5}, "outage_beyond_horizon"},
		{"spread longer than the horizon", map[string]any{"type": "INCREASED_VOLUME", "count": 2, "min_amount_minor": 1, "max_amount_minor": 5, "spread_slots": 5}, "spread_beyond_horizon"},
	}
	for _, tc := range cases {
		r := c.addDisruption(id, tc.body)
		if r.Status != 422 || r.errCode() != tc.code {
			t.Errorf("%s: %d %s", tc.name, r.Status, r.Raw)
		}
	}
	if n := rowCount(t, c.pool, `SELECT count(*) FROM audit_events WHERE action = 'SCENARIO_DISRUPTION_ADDED'`); n != 0 {
		t.Errorf("%d disruptions stored from refused requests", n)
	}
	// The boundary values are accepted, and the combinations that cannot work are refused when they appear.
	c.mustStatus(c.addDisruption(id, map[string]any{"type": "LIQUIDITY_SHOCK", "bank_id": banks[0], "amount_minor": balance}), 201)
	c.mustStatus(c.addDisruption(id, map[string]any{"type": "BANK_OUTAGE", "bank_id": banks[1], "duration_slots": 4}), 201)
	c.mustStatus(c.addDisruption(id, map[string]any{"type": "PAYMENT_DELAY", "payment_id": payments[0], "delay_slots": 3}), 201)
	for name, tc := range map[string]struct {
		body map[string]any
		code string
	}{
		"the same shock twice":      {map[string]any{"type": "LIQUIDITY_SHOCK", "bank_id": banks[0], "amount_minor": 1}, "duplicate_disruption"},
		"failing a delayed payment": {map[string]any{"type": "PAYMENT_FAILURE", "payment_id": payments[0]}, "conflicting_disruptions"},
		"the same delay twice":      {map[string]any{"type": "PAYMENT_DELAY", "payment_id": payments[0], "delay_slots": 1}, "duplicate_disruption"},
		"the same outage twice":     {map[string]any{"type": "BANK_OUTAGE", "bank_id": banks[1], "duration_slots": 1}, "duplicate_disruption"},
	} {
		if r := c.addDisruption(id, tc.body); r.Status != 422 || r.errCode() != tc.code {
			t.Errorf("%s: %d %s", name, r.Status, r.Raw)
		}
	}
	c.mustStatus(c.addDisruption(id, map[string]any{"type": "INCREASED_VOLUME", "count": 2, "min_amount_minor": 1, "max_amount_minor": 5, "spread_slots": 4}), 201)
	if r := c.addDisruption(id, map[string]any{"type": "INCREASED_VOLUME", "count": 3, "min_amount_minor": 1, "max_amount_minor": 5, "spread_slots": 1}); r.Status != 422 || r.errCode() != "duplicate_disruption" {
		t.Errorf("a second volume increase: %d %s", r.Status, r.Raw)
	}
	// A scenario that passed every check can be analyzed.
	c.mustStatus(c.analyze(id, "PRIORITY"), 201)

	// One active bank is not enough for extra payments.
	_, pool := freshDB(t)
	lone := newScenarioAPIOn(t, pool, url, scenario.Limits{})
	simBank(t, pool, 100)
	loneID, _ := lone.newScenario("lone", 1)
	if r := lone.addDisruption(loneID, map[string]any{"type": "INCREASED_VOLUME", "count": 1, "min_amount_minor": 1, "max_amount_minor": 5, "spread_slots": 1}); r.Status != 422 || r.errCode() != "not_enough_banks" {
		t.Errorf("one bank: %d %s", r.Status, r.Raw)
	}
}
