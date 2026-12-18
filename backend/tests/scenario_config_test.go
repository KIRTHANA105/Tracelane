package tests

// Phase 6, Stop B: S11 (the config belongs to the saved results), the shapes of disruptions, and S12 (limits).
// These tests use a stand-in for the simulator (simStub) so that the order of overlapping requests is exact.

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/clearset/backend/internal/scenario"
)

// ---------- S11: the config belongs to the saved results ----------

// A result computed from an old config must not be saved, and a config cannot change after a result is saved,
// in either order of two requests that overlap. The stub holds one request until the other has finished.
func TestS11AnalysisAndDisruptionRaceInBothOrders(t *testing.T) {
	stub := newSimStub(t)
	c := newScenarioAPI(t, stub.srv.URL, scenario.Limits{})
	banks, payments := smallNetwork(t, c.pool, 4, 8)
	dis := func(i int) map[string]any {
		return map[string]any{"type": "PAYMENT_FAILURE", "payment_id": payments[i]}
	}

	t.Run("the disruption lands while the analysis runs: the analysis is not saved", func(t *testing.T) {
		id, _ := c.newScenario("race 1", 1)
		gate := make(chan struct{})
		stub.set(func(s *simStub) { s.simGate = gate })
		var res response
		var wg sync.WaitGroup
		wg.Go(func() {
			res, _ = c.send("POST", "/api/v1/scenarios/"+id+"/analyze", map[string]any{"strategy": "FIFO"}, nil)
		})
		stub.waitInFlight(t, 1) // the analysis has read the config (no disruptions) and waits for the simulator
		c.mustStatus(c.addDisruption(id, dis(0)), 201)
		close(gate)
		wg.Wait()
		if res.Status != 409 || res.errCode() != "scenario_config_changed" {
			t.Fatalf("analysis: %d %s", res.Status, res.Raw)
		}
		if n := rowCount(t, c.pool, `SELECT count(*) FROM scenario_results WHERE scenario_id = $1`, id); n != 0 {
			t.Errorf("%d results saved from the old config", n)
		}
		stub.set(func(s *simStub) { s.simGate = nil })
		c.mustStatus(c.analyze(id, "FIFO"), 201) // analyzing again uses the new config and is saved
	})

	t.Run("the analysis is saved while the disruption is being checked: the disruption is refused", func(t *testing.T) {
		id, _ := c.newScenario("race 2", 1)
		gate := make(chan struct{})
		stub.set(func(s *simStub) { s.valGate = gate })
		var res response
		var wg sync.WaitGroup
		wg.Go(func() { res, _ = c.send("POST", "/api/v1/scenarios/"+id+"/disruptions", dis(1), nil) })
		for deadline := time.Now().Add(10 * time.Second); stub.inVal.Load() < 1 && time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		}
		if stub.inVal.Load() < 1 {
			t.Fatal("the disruption never reached the simulator")
		}
		c.mustStatus(c.analyze(id, "FIFO"), 201)
		close(gate)
		wg.Wait()
		if res.Status != 409 || res.errCode() != "scenario_locked" {
			t.Fatalf("disruption: %d %s", res.Status, res.Raw)
		}
		cfg := c.mustStatus(c.do("GET", "/api/v1/scenarios/"+id, nil, nil), 200)
		if len(cfg.Body["disruptions"].([]any)) != 0 || cfg.Body["config_locked"] != true {
			t.Errorf("config changed after the result: %s", cfg.Raw)
		}
		stub.set(func(s *simStub) { s.valGate = nil })
	})

	t.Run("two disruptions checked at once: only one can be added to the same config", func(t *testing.T) {
		id, _ := c.newScenario("race 3", 1)
		gate := make(chan struct{})
		stub.set(func(s *simStub) { s.valGate = gate })
		res := make([]response, 2)
		var wg sync.WaitGroup
		for i := range 2 {
			wg.Go(func() { res[i], _ = c.send("POST", "/api/v1/scenarios/"+id+"/disruptions", dis(4+i), nil) })
		}
		for deadline := time.Now().Add(10 * time.Second); stub.inVal.Load() < 2 && time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		}
		close(gate)
		wg.Wait()
		stub.set(func(s *simStub) { s.valGate = nil })
		ok, changed := 0, 0
		for _, r := range res {
			switch {
			case r.Status == 201:
				ok++
			case r.Status == 409 && r.errCode() == "scenario_config_changed":
				changed++
			default:
				t.Errorf("%d %s", r.Status, r.Raw)
			}
		}
		if ok != 1 || changed != 1 {
			t.Errorf("%d added, %d told to retry", ok, changed)
		}
		cfg := c.mustStatus(c.do("GET", "/api/v1/scenarios/"+id, nil, nil), 200)
		if n := len(cfg.Body["disruptions"].([]any)); n != 1 {
			t.Errorf("%d disruptions stored", n) // none lost, none doubled
		}
	})

	t.Run("after the first saved result every disruption gets 409", func(t *testing.T) {
		id, _ := c.newScenario("locked", 1)
		c.mustStatus(c.addDisruption(id, dis(2)), 201)
		c.mustStatus(c.analyze(id, "FIFO"), 201)
		before := rowCount(t, c.pool, `SELECT count(*) FROM audit_events`)
		for _, d := range []map[string]any{dis(3), dis(2), {"type": "BANK_OUTAGE", "bank_id": banks[0], "duration_slots": 1}} {
			if r := c.addDisruption(id, d); r.Status != 409 || r.errCode() != "scenario_locked" {
				t.Errorf("%v: %d %s", d, r.Status, r.Raw)
			}
		}
		if n := rowCount(t, c.pool, `SELECT count(*) FROM audit_events`); n != before {
			t.Errorf("rejected disruptions wrote %d audit events", n-before)
		}
		c.mustStatus(c.analyze(id, "PRIORITY"), 201) // still locked after a result for the other strategy
		c.mustStatus(c.addDisruption(id, dis(3)), 409)
	})
}

// The database itself refuses both halves, with no help from the API: a config change after a result, and a
// result from a stale config, even when the two transactions overlap.
func TestS11TheDatabaseEnforcesIt(t *testing.T) {
	_, pool := freshDB(t)
	ctx := context.Background()
	snapID := rawSnapshot(t, pool, emptySnapshot)
	body := []byte(`{"engine_version":"raw-1","disclaimer":"x"}`)
	newConfig := `{"disruptions":[{"type":"PAYMENT_FAILURE","payment_id":"00000000-0000-0000-0000-000000000001"}]}`

	t.Run("config change after a result", func(t *testing.T) {
		id, h := rawScenario(t, pool, snapID)
		if _, err := pool.Exec(ctx, `UPDATE scenarios SET disruption_config = $2 WHERE id = $1`, id, newConfig); err != nil {
			t.Fatalf("a change before any result: %v", err) // allowed
		}
		var h2 string
		if err := pool.QueryRow(ctx, `SELECT scenario_config_sha256(disruption_config) FROM scenarios WHERE id = $1`, id).Scan(&h2); err != nil {
			t.Fatal(err)
		}
		if h2 == h {
			t.Fatal("the config hash did not change with the config")
		}
		if err := rawResult(pool, id, h2, body, sha256Hex(body)); err != nil {
			t.Fatal(err)
		}
		_, err := pool.Exec(ctx, `UPDATE scenarios SET disruption_config = '{"disruptions":[]}' WHERE id = $1`, id)
		if e := pgErr(t, err); e.ConstraintName != "scenario_config_locked" {
			t.Errorf("update after a result: %v", err)
		}
	})

	t.Run("an update that overlaps the saving of a result waits for it and then fails", func(t *testing.T) {
		id, h := rawScenario(t, pool, snapID)
		saver, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := saver.Exec(ctx, `INSERT INTO scenario_results (scenario_id, strategy, metrics_json, engine_version, result_bytes, result_hash, config_sha256)
			VALUES ($1, 'FIFO', '{}', 'raw-1', $2, $3, $4)`, id, body, sha256Hex(body), h); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() {
			_, err := pool.Exec(ctx, `UPDATE scenarios SET disruption_config = $2 WHERE id = $1`, id, newConfig)
			done <- err
		}()
		select {
		case err := <-done:
			t.Fatalf("the update did not wait for the open result transaction: %v", err)
		case <-time.After(300 * time.Millisecond):
		}
		if err := saver.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if e := pgErr(t, <-done); e.ConstraintName != "scenario_config_locked" {
			t.Errorf("update after the result committed: %v", e)
		}
	})

	t.Run("a result that overlaps a config change waits for it and then fails", func(t *testing.T) {
		id, h := rawScenario(t, pool, snapID)
		changer, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := changer.Exec(ctx, `UPDATE scenarios SET disruption_config = $2 WHERE id = $1`, id, newConfig); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- rawResult(pool, id, h, body, sha256Hex(body)) }() // computed from the config before the change
		select {
		case err := <-done:
			t.Fatalf("the insert did not wait for the open config change: %v", err)
		case <-time.After(300 * time.Millisecond):
		}
		if err := changer.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if e := pgErr(t, <-done); e.ConstraintName != "scenario_result_config_changed" {
			t.Errorf("insert after the config changed: %v", e)
		}
		if n := rowCount(t, pool, `SELECT count(*) FROM scenario_results WHERE scenario_id = $1`, id); n != 0 {
			t.Errorf("%d results saved", n)
		}
	})
}

// ---------- disruption shapes (the checks that need no simulator) ----------

func TestDisruptionShapeErrors(t *testing.T) {
	stub := newSimStub(t)
	c := newScenarioAPI(t, stub.srv.URL, scenario.Limits{})
	banks, payments := smallNetwork(t, c.pool, 3, 4)
	id, _ := c.newScenario("shapes", 1)
	cases := []struct {
		name  string
		body  map[string]any
		field string
	}{
		{"no type", map[string]any{}, "type"},
		{"unknown type", map[string]any{"type": "EARTHQUAKE"}, "type"},
		{"delay without payment", map[string]any{"type": "PAYMENT_DELAY", "delay_slots": 1}, "payment_id"},
		{"delay without slots", map[string]any{"type": "PAYMENT_DELAY", "payment_id": payments[0]}, "delay_slots"},
		{"delay 0 slots", map[string]any{"type": "PAYMENT_DELAY", "payment_id": payments[0], "delay_slots": 0}, "delay_slots"},
		{"delay 51 slots", map[string]any{"type": "PAYMENT_DELAY", "payment_id": payments[0], "delay_slots": 51}, "delay_slots"},
		{"delay with a bank", map[string]any{"type": "PAYMENT_DELAY", "payment_id": payments[0], "delay_slots": 1, "bank_id": banks[0]}, "bank_id"},
		{"payment id", map[string]any{"type": "PAYMENT_FAILURE", "payment_id": "p1"}, "payment_id"},
		{"failure with slots", map[string]any{"type": "PAYMENT_FAILURE", "payment_id": payments[0], "delay_slots": 1}, "delay_slots"},
		{"shock 0", map[string]any{"type": "LIQUIDITY_SHOCK", "bank_id": banks[0], "amount_minor": 0}, "amount_minor"},
		{"shock over 10^15", map[string]any{"type": "LIQUIDITY_SHOCK", "bank_id": banks[0], "amount_minor": 1_000_000_000_000_001}, "amount_minor"},
		{"shock float", map[string]any{"type": "LIQUIDITY_SHOCK", "bank_id": banks[0], "amount_minor": 1.5}, "amount_minor"},
		{"outage 0", map[string]any{"type": "BANK_OUTAGE", "bank_id": banks[0], "duration_slots": 0}, "duration_slots"},
		{"outage bank id", map[string]any{"type": "BANK_OUTAGE", "bank_id": "x", "duration_slots": 1}, "bank_id"},
		{"volume 1001", map[string]any{"type": "INCREASED_VOLUME", "count": 1001, "min_amount_minor": 1, "max_amount_minor": 2, "spread_slots": 1}, "count"},
		{"volume missing spread", map[string]any{"type": "INCREASED_VOLUME", "count": 1, "min_amount_minor": 1, "max_amount_minor": 2}, "spread_slots"},
		{"volume min over max", map[string]any{"type": "INCREASED_VOLUME", "count": 1, "min_amount_minor": 3, "max_amount_minor": 2, "spread_slots": 1}, "min_amount_minor"},
		{"unknown field", map[string]any{"type": "PAYMENT_FAILURE", "payment_id": payments[0], "reason": "x"}, "reason"},
	}
	for _, tc := range cases {
		r := c.addDisruption(id, tc.body)
		if r.Status != 400 || len(r.fieldErrors()) == 0 || r.fieldErrors()[0] != tc.field {
			t.Errorf("%s: %d %s", tc.name, r.Status, r.Raw)
		}
	}
	if _, val := stub.calls(); val != 0 {
		t.Errorf("%d malformed disruptions reached the simulator", val)
	}
	if n := rowCount(t, c.pool, `SELECT count(*) FROM audit_events WHERE action = 'SCENARIO_DISRUPTION_ADDED'`); n != 0 {
		t.Errorf("%d audit events", n)
	}
	// Good ones: stored in the order given, in canonical form (type upper-cased, ids lower-cased).
	c.mustStatus(c.addDisruption(id, map[string]any{"type": "payment_failure", "payment_id": strings.ToUpper(payments[0])}), 201)
	r := c.mustStatus(c.addDisruption(id, map[string]any{"type": "LIQUIDITY_SHOCK", "bank_id": banks[1], "amount_minor": 5}), 201)
	// Decoded again, not compared as text: the order of the keys inside an object is not part of the contract.
	var got []scenario.Disruption
	raw, _ := json.Marshal(r.Body["disruptions"])
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	want := []scenario.Disruption{{Type: "PAYMENT_FAILURE", PaymentID: payments[0]}, {Type: "LIQUIDITY_SHOCK", BankID: banks[1], AmountMinor: 5}}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("disruptions = %+v, want %+v", got, want)
	}
}

// ---------- S12: limits fail explicitly and save nothing ----------

const everythingWritten = `SELECT (SELECT count(*) FROM snapshots) + (SELECT count(*) FROM scenarios) +
	(SELECT count(*) FROM scenario_results) + (SELECT count(*) FROM audit_events)`

func detailsOf(r response) map[string]any {
	return r.Body["error"].(map[string]any)["details"].(map[string]any)
}

// Each limit is tested at the limit (accepted) and one over it (422), by lowering the limit instead of
// building a huge network. TestS12DefaultLimits and the 1,001-bank test show the real numbers.
func TestS12LimitsGive422AndSaveNothing(t *testing.T) {
	stub := newSimStub(t)

	t.Run("banks", func(t *testing.T) {
		c := newScenarioAPI(t, stub.srv.URL, scenario.Limits{MaxBanks: 6})
		smallNetwork(t, c.pool, 6, 3)
		c.mustStatus(c.createScenario("six banks", 1, nil), 201)
		simBank(t, c.pool, 0)
		n := rowCount(t, c.pool, everythingWritten)
		r := c.mustStatus(c.createScenario("seven banks", 1, nil), 422)
		if r.errCode() != "network_too_large" || detailsOf(r)["max_banks"].(float64) != 6 {
			t.Errorf("%s", r.Raw)
		}
		if m := rowCount(t, c.pool, everythingWritten); m != n {
			t.Errorf("a refused request wrote %d rows", m-n)
		}
	})
	t.Run("payments", func(t *testing.T) {
		c := newScenarioAPI(t, stub.srv.URL, scenario.Limits{MaxPayments: 5})
		banks, _ := smallNetwork(t, c.pool, 3, 5) // 5 open payments
		c.mustStatus(c.createScenario("five", 1, nil), 201)
		queuedPayment(t, c.pool, banks[0], banks[1], 10)
		n := rowCount(t, c.pool, everythingWritten)
		r := c.mustStatus(c.createScenario("six", 1, nil), 422)
		if r.errCode() != "network_too_large" || detailsOf(r)["max_payments"].(float64) != 5 {
			t.Errorf("%s", r.Raw)
		}
		if m := rowCount(t, c.pool, everythingWritten); m != n {
			t.Errorf("a refused request wrote %d rows", m-n)
		}
		// A payment that is no longer open is not part of a snapshot, so it does not count.
		if _, err := c.pool.Exec(context.Background(), `UPDATE payments SET status = 'REJECTED', status_reason = 'SIMULATED_TEST' WHERE id = (SELECT id FROM payments WHERE status = 'QUEUED' LIMIT 1)`); err != nil {
			t.Fatal(err)
		}
		c.mustStatus(c.createScenario("five again", 1, nil), 201)
	})
	t.Run("snapshot bytes", func(t *testing.T) {
		_, pool := freshDB(t)
		smallNetwork(t, pool, 3, 3)
		probe := newScenarioAPIOn(t, pool, stub.srv.URL, scenario.Limits{})
		size := int(probe.mustStatus(probe.createScenario("probe", 1, nil), 201).Body["snapshot"].(map[string]any)["size_bytes"].(float64))
		// as_of is written without trailing zeros, so two snapshots of the same network can differ by a few
		// bytes (at most 7). The limits are set clearly above and clearly below the probe's size.
		const slack = 20
		atLimit := newScenarioAPIOn(t, pool, stub.srv.URL, scenario.Limits{MaxSnapshotBytes: size + slack})
		atLimit.mustStatus(atLimit.createScenario("fits", 1, nil), 201)
		below := newScenarioAPIOn(t, pool, stub.srv.URL, scenario.Limits{MaxSnapshotBytes: size - slack})
		n := rowCount(t, pool, everythingWritten)
		r := below.mustStatus(below.createScenario("too big", 1, nil), 422)
		if r.errCode() != "snapshot_too_large" || detailsOf(r)["max_snapshot_bytes"].(float64) != float64(size-slack) {
			t.Errorf("%s", r.Raw)
		}
		if m := rowCount(t, pool, everythingWritten); m != n {
			t.Errorf("a refused request wrote %d rows", m-n)
		}
	})
	t.Run("disruptions", func(t *testing.T) {
		c := newScenarioAPI(t, stub.srv.URL, scenario.Limits{})
		_, payments := smallNetwork(t, c.pool, 3, 25)
		id, _ := c.newScenario("twenty", 1)
		for i := range 20 {
			c.mustStatus(c.addDisruption(id, map[string]any{"type": "PAYMENT_FAILURE", "payment_id": payments[i]}), 201)
		}
		n := rowCount(t, c.pool, everythingWritten)
		_, v := stub.calls()
		r := c.mustStatus(c.addDisruption(id, map[string]any{"type": "PAYMENT_FAILURE", "payment_id": payments[20]}), 422)
		if r.errCode() != "too_many_disruptions" || detailsOf(r)["max_disruptions"].(float64) != 20 {
			t.Errorf("%s", r.Raw)
		}
		if m := rowCount(t, c.pool, everythingWritten); m != n {
			t.Errorf("a refused request wrote %d rows", m-n)
		}
		if _, v2 := stub.calls(); v2 != v {
			t.Error("the 21st disruption was sent to the simulator")
		}
	})
	t.Run("simulation too large (the simulator's limit, passed on)", func(t *testing.T) {
		c := newScenarioAPI(t, stub.srv.URL, scenario.Limits{})
		smallNetwork(t, c.pool, 3, 4)
		id, _ := c.newScenario("big", 1)
		stub.set(func(s *simStub) {
			s.refuse = `{"error":{"code":"simulation_too_large","message":"the scenario needs more than 25000 settlement attempts","details":{"max_attempts":25000}}}`
		})
		defer stub.set(func(s *simStub) { s.refuse = "" })
		n := rowCount(t, c.pool, everythingWritten)
		r := c.mustStatus(c.analyze(id, "FIFO"), 422)
		if r.errCode() != "simulation_too_large" || detailsOf(r)["max_attempts"].(float64) != 25000 {
			t.Errorf("%s", r.Raw)
		}
		if m := rowCount(t, c.pool, everythingWritten); m != n {
			t.Errorf("a refused analysis wrote %d rows", m-n)
		}
	})
	t.Run("validation_failed from the simulator is this API's bug, not a user error", func(t *testing.T) {
		c := newScenarioAPI(t, stub.srv.URL, scenario.Limits{})
		smallNetwork(t, c.pool, 3, 4)
		id, _ := c.newScenario("bug", 1)
		stub.set(func(s *simStub) {
			s.refuse = `{"error":{"code":"validation_failed","message":"request validation failed"}}`
		})
		defer stub.set(func(s *simStub) { s.refuse = "" })
		if r := c.analyze(id, "FIFO"); r.Status != 502 || r.errCode() != "analysis_error" {
			t.Errorf("%d %s", r.Status, r.Raw)
		}
	})
}

func TestS12DefaultLimits(t *testing.T) {
	d := scenario.DefaultLimits()
	if d.MaxBanks != 1_000 || d.MaxPayments != 5_000 || d.MaxSnapshotBytes != 4<<20 || d.MaxSnapshots != 1_000 ||
		d.MaxConcurrent != 2 || scenario.MaxDisruptions != 20 {
		t.Errorf("defaults changed: %+v", d)
	}
}

// The default bank limit is real: 1,001 banks are refused, with nothing stored. (Payments are tested at a lowered
// limit; building 5,001 payments would only make the test slow.)
func TestS12DefaultBankLimitWithARealNetwork(t *testing.T) {
	stub := newSimStub(t)
	c := newScenarioAPI(t, stub.srv.URL, scenario.Limits{})
	ctx := context.Background()
	if _, err := c.pool.Exec(ctx, `INSERT INTO banks (bank_code, name) SELECT 'LIM' || lpad(g::text, 5, '0'), 'Simulated Limit Bank' FROM generate_series(1, 1000) g`); err != nil {
		t.Fatal(err)
	}
	if _, err := c.pool.Exec(ctx, `INSERT INTO accounts (bank_id, currency) SELECT id, 'INR' FROM banks WHERE NOT is_system`); err != nil {
		t.Fatal(err)
	}
	r := c.mustStatus(c.createScenario("1000 banks", 1, nil), 201)
	if r.Body["snapshot"].(map[string]any)["bank_count"].(float64) != 1000 {
		t.Errorf("%s", r.Raw)
	}
	if _, err := c.pool.Exec(ctx, `INSERT INTO banks (bank_code, name) VALUES ('LIM99999', 'Simulated Limit Bank')`); err != nil {
		t.Fatal(err)
	}
	r = c.mustStatus(c.createScenario("1001 banks", 1, nil), 422)
	if r.errCode() != "network_too_large" || detailsOf(r)["max_banks"].(float64) != 1000 {
		t.Errorf("%s", r.Raw)
	}
	if n := rowCount(t, c.pool, `SELECT count(*) FROM snapshots`); n != 1 {
		t.Errorf("%d snapshots", n)
	}
}
