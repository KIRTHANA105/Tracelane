package tests

// Phase 6, Stop B: the snapshot cap (S13), the cap on simulations in progress (429), and how results are saved
// (replay, large answers, bad answers), with a stand-in for the simulator.

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/clearset/backend/internal/scenario"
)

// ---------- S13: the snapshot cap ----------

func TestS13SnapshotCap(t *testing.T) {
	stub := newSimStub(t)
	const cap = 3
	c := newScenarioAPI(t, stub.srv.URL, scenario.Limits{MaxSnapshots: cap})
	smallNetwork(t, c.pool, 3, 5)
	var ids, snaps []string
	for i := range cap {
		id, sn := c.newScenario("s"+strconv.Itoa(i), int64(i))
		ids, snaps = append(ids, id), append(snaps, sn)
	}
	counts := func() [4]int {
		return [4]int{rowCount(t, c.pool, `SELECT count(*) FROM snapshots`), rowCount(t, c.pool, `SELECT count(*) FROM scenarios`),
			rowCount(t, c.pool, `SELECT count(*) FROM scenario_results`), rowCount(t, c.pool, `SELECT count(*) FROM audit_events`)}
	}
	before := counts()
	r := c.mustStatus(c.createScenario("one too many", 9, nil), 409)
	e := r.Body["error"].(map[string]any)
	d := detailsOf(r)
	msg := e["message"].(string)
	if e["code"] != "snapshot_limit_reached" || d["limit"].(float64) != cap || d["stored"].(float64) != cap ||
		!strings.Contains(msg, "never deleted") || !strings.Contains(msg, "base_snapshot_id") || !strings.Contains(msg, "SCENARIO_MAX_SNAPSHOTS") {
		t.Errorf("%s", r.Raw)
	}
	if after := counts(); after != before {
		t.Errorf("a refused request wrote rows: %v -> %v", before, after)
	}

	// At the cap, everything that stores no new snapshot still works.
	c.mustStatus(c.createScenario("reuse", 9, map[string]any{"base_snapshot_id": snaps[0]}), 201)
	c.mustStatus(c.addDisruption(ids[1], map[string]any{"type": "BANK_OUTAGE", "bank_id": mustFirstBank(t, c), "duration_slots": 2}), 201)
	c.mustStatus(c.analyze(ids[2], "FIFO"), 201)
	c.mustStatus(c.analyze(ids[2], "FIFO"), 200)
	c.mustStatus(c.do("GET", "/api/v1/scenarios/"+ids[2]+"?strategy=FIFO", nil, nil), 200)
	if n := rowCount(t, c.pool, `SELECT count(*) FROM snapshots`); n != cap {
		t.Errorf("%d snapshots", n)
	}

	// There is no way to free a slot: no delete, no purge, no edit.
	for _, tc := range []struct{ method, path string }{
		{"DELETE", "/api/v1/scenarios/" + ids[0]}, {"DELETE", "/api/v1/scenarios"}, {"PUT", "/api/v1/scenarios/" + ids[0]},
		{"PATCH", "/api/v1/scenarios/" + ids[0]}, {"POST", "/api/v1/snapshots/purge"}, {"DELETE", "/api/v1/snapshots/" + snaps[0]},
		{"GET", "/api/v1/snapshots"},
	} {
		if r := c.do(tc.method, tc.path, map[string]any{"reason": "x"}, nil); r.Status != 404 && r.Status != 405 {
			t.Errorf("%s %s: %d", tc.method, tc.path, r.Status)
		}
	}
	if after := counts(); after[0] != cap || after[1] != before[1]+1 {
		t.Errorf("counts after: %v", after)
	}
}

func mustFirstBank(t *testing.T, c *apiClient) string {
	t.Helper()
	var id string
	if err := c.pool.QueryRow(context.Background(), `SELECT id FROM banks WHERE NOT is_system ORDER BY id LIMIT 1`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// Concurrent creations cannot pass the cap together: the count and the insert are under one advisory lock.
func TestS13ConcurrentCreationsCannotPassTheCap(t *testing.T) {
	stub := newSimStub(t)
	const cap, requests = 4, 14
	c := newScenarioAPI(t, stub.srv.URL, scenario.Limits{MaxSnapshots: cap})
	smallNetwork(t, c.pool, 3, 5)
	res := c.sendConcurrently(requests, "POST", "/api/v1/scenarios", func(i int) any {
		return map[string]any{"name": "c" + strconv.Itoa(i), "seed": i}
	})
	created, refused := 0, 0
	for _, r := range res {
		switch {
		case r.Status == 201:
			created++
		case r.Status == 409 && r.errCode() == "snapshot_limit_reached":
			refused++
		default:
			t.Errorf("unexpected %d %s", r.Status, r.Raw)
		}
	}
	if created != cap || refused != requests-cap {
		t.Errorf("%d created, %d refused; want %d and %d", created, refused, cap, requests-cap)
	}
	if n, m := rowCount(t, c.pool, `SELECT count(*) FROM snapshots`), rowCount(t, c.pool, `SELECT count(*) FROM scenarios`); n != cap || m != cap {
		t.Errorf("%d snapshots, %d scenarios", n, m)
	}
}

// ---------- the cap on simulations in progress: 429 with Retry-After ----------

func TestSimulationCapacityGives429WithRetryAfter(t *testing.T) {
	stub := newSimStub(t)
	c := newScenarioAPI(t, stub.srv.URL, scenario.Limits{MaxConcurrent: 2})
	smallNetwork(t, c.pool, 3, 5)
	id1, _ := c.newScenario("a", 1)
	id2, _ := c.newScenario("b", 1)
	id3, _ := c.newScenario("c", 1)
	gate := make(chan struct{})
	stub.set(func(s *simStub) { s.simGate = gate })

	var wg sync.WaitGroup
	results := make([]response, 2)
	for i, id := range []string{id1, id2} {
		wg.Go(func() {
			results[i], _ = c.send("POST", "/api/v1/scenarios/"+id+"/analyze", map[string]any{"strategy": "FIFO"}, nil)
		})
	}
	stub.waitInFlight(t, 2)

	over := c.do("POST", "/api/v1/scenarios/"+id3+"/analyze", map[string]any{"strategy": "FIFO"}, nil)
	if over.Status != 429 || over.errCode() != "simulation_capacity_reached" || over.Header.Get("Retry-After") != "5" {
		t.Errorf("third analysis: %d, Retry-After %q, %s", over.Status, over.Header.Get("Retry-After"), over.Raw)
	} else if detailsOf(over)["max_concurrent_simulations"].(float64) != 2 {
		t.Errorf("details %v", detailsOf(over))
	}
	// Checking a disruption runs the simulator's checks, so it counts too.
	dis := c.addDisruption(id3, map[string]any{"type": "BANK_OUTAGE", "bank_id": mustFirstBank(t, c), "duration_slots": 1})
	if dis.Status != 429 || dis.Header.Get("Retry-After") != "5" {
		t.Errorf("disruption: %d %s", dis.Status, dis.Raw)
	}
	// Reading and creating are not limited.
	c.mustStatus(c.do("GET", "/api/v1/scenarios/"+id3, nil, nil), 200)
	c.mustStatus(c.createScenario("created while busy", 1, nil), 201)
	if n := rowCount(t, c.pool, `SELECT count(*) FROM scenario_results WHERE scenario_id = $1`, id3); n != 0 {
		t.Errorf("the refused analysis saved %d results", n)
	}
	close(gate)
	wg.Wait()
	for i, r := range results {
		if r.Status != 201 {
			t.Errorf("analysis %d: %d %s", i, r.Status, r.Raw)
		}
	}
	// The slots are free again, also after a request that failed.
	stub.set(func(s *simStub) {
		s.simGate = nil
		s.refuse = `{"error":{"code":"simulation_too_large","message":"too big"}}`
	})
	c.mustStatus(c.analyze(id3, "FIFO"), 422)
	stub.set(func(s *simStub) { s.refuse = "" })
	c.mustStatus(c.analyze(id3, "FIFO"), 201)
}

// ---------- results: replay with a stub, large answers, bad answers ----------

func TestAnalyzeReplayMismatchKeepsBothResults(t *testing.T) {
	stub := newSimStub(t)
	c := newScenarioAPI(t, stub.srv.URL, scenario.Limits{})
	smallNetwork(t, c.pool, 3, 5)
	id, _ := c.newScenario("replay", 4)
	stub.set(func(s *simStub) {
		s.answerFn = func(call int, strategy string, seed int64) string { return simAnswer(strategy, seed, call) } // a new answer every call
	})
	first := c.mustStatus(c.analyze(id, "FIFO"), 201)
	if first.Body["saved"] != true || first.Body["replay"] != nil || first.str("result_hash") != sha256Hex(simulationOf(t, first)) {
		t.Errorf("first: %s", first.Raw)
	}
	second := c.mustStatus(c.analyze(id, "FIFO"), 200)
	rp := second.Body["replay"].(map[string]any)
	if second.Body["saved"] != true || rp["matches"] != false || rp["added_result_row"] != true || rp["previous_result_id"] != first.str("result_id") ||
		rp["previous_result_hash"] != first.str("result_hash") || second.str("result_hash") == first.str("result_hash") {
		t.Errorf("mismatch: %s", second.Raw)
	}
	if n := rowCount(t, c.pool, `SELECT count(*) FROM scenario_results WHERE scenario_id = $1 AND strategy = 'FIFO'`, id); n != 2 {
		t.Errorf("%d results, want the first and the different second", n)
	}
	var h string // the first row is untouched
	if err := c.pool.QueryRow(context.Background(), `SELECT result_hash FROM scenario_results WHERE id = $1`, first.str("result_id")).Scan(&h); err != nil || h != first.str("result_hash") {
		t.Errorf("first result: %s %v", h, err)
	}
	if n := rowCount(t, c.pool, `SELECT count(*) FROM audit_events WHERE entity_id = $1 AND action = 'SCENARIO_REPLAY_MISMATCH'`, id); n != 1 {
		t.Errorf("%d mismatch events", n)
	}
	g := c.mustStatus(c.do("GET", "/api/v1/scenarios/"+id+"?strategy=fifo", nil, nil), 200) // the latest result is the one shown
	if g.Body["result"].(map[string]any)["result_hash"] != second.str("result_hash") || len(g.Body["results"].([]any)) != 2 {
		t.Errorf("get: %s", g.Raw)
	}

	// An identical answer adds an audit event and no row.
	stub.set(func(s *simStub) {
		s.answerFn = func(_ int, strategy string, seed int64) string { return simAnswer(strategy, seed, 99) }
	})
	c.mustStatus(c.analyze(id, "FIFO"), 200) // differs from the latest: a third row, reported as a mismatch
	third := c.mustStatus(c.analyze(id, "FIFO"), 200)
	if third.Body["saved"] != false || third.Body["replay"].(map[string]any)["matches"] != true || third.str("result_id") == "" {
		t.Errorf("identical replay: %s", third.Raw)
	}
	if n := rowCount(t, c.pool, `SELECT count(*) FROM scenario_results WHERE scenario_id = $1`, id); n != 3 {
		t.Errorf("%d results", n)
	}
	if n := rowCount(t, c.pool, `SELECT count(*) FROM audit_events WHERE entity_id = $1 AND action = 'SCENARIO_REPLAYED'`, id); n != 1 {
		t.Errorf("%d replay events", n)
	}
}

func TestAnalyzeRequestErrors(t *testing.T) {
	stub := newSimStub(t)
	c := newScenarioAPI(t, stub.srv.URL, scenario.Limits{})
	smallNetwork(t, c.pool, 3, 5)
	id, _ := c.newScenario("errors", 1)
	for _, tc := range []struct {
		body   any
		status int
		code   string
	}{
		{map[string]any{}, 400, "validation_failed"},
		{map[string]any{"strategy": "RANDOM"}, 400, "validation_failed"},
		{map[string]any{"strategy": "FEASIBLE_FIRST", "recovery": map[string]any{}}, 400, "validation_failed"},
		{map[string]any{"strategy": "cp_sat", "settings": map[string]any{"max_wall_seconds": 99}}, 400, "validation_failed"},
		{map[string]any{"strategy": "FIFO", "seed": 5}, 400, "validation_failed"},
	} {
		if r := c.do("POST", "/api/v1/scenarios/"+id+"/analyze", tc.body, nil); r.Status != tc.status || r.errCode() != tc.code {
			t.Errorf("%v: %d %s", tc.body, r.Status, r.Raw)
		}
	}
	none := "00000000-0000-0000-0000-000000000001"
	if r := c.do("POST", "/api/v1/scenarios/"+none+"/analyze", map[string]any{"strategy": "FIFO"}, nil); r.Status != 404 {
		t.Errorf("unknown scenario: %d", r.Status)
	}
	if r := c.do("POST", "/api/v1/scenarios/"+none+"/disruptions", map[string]any{"type": "PAYMENT_FAILURE", "payment_id": none}, nil); r.Status != 404 {
		t.Errorf("unknown scenario (disruption): %d", r.Status)
	}
	if sim, _ := stub.calls(); sim != 0 {
		t.Errorf("%d refused requests reached the simulator", sim)
	}

	// An answer that is not a simulation of this request is never saved.
	for name, answer := range map[string]string{
		"wrong strategy": simAnswer("PRIORITY", 1, 0),
		"wrong seed":     simAnswer("FIFO", 2, 0),
		"no baseline":    `{"engine_version":"x","disclaimer":"d","strategy":"FIFO","seed":1}`,
		"no disclaimer":  `{"engine_version":"x","strategy":"FIFO","seed":1}`,
		"not an object":  `[1]`,
	} {
		stub.set(func(s *simStub) { s.answerFn = func(int, string, int64) string { return answer } })
		if r := c.analyze(id, "FIFO"); r.Status != 502 || r.errCode() != "analysis_error" {
			t.Errorf("%s: %d %s", name, r.Status, r.Raw)
		}
	}
	if n := rowCount(t, c.pool, `SELECT count(*) FROM scenario_results`); n != 0 {
		t.Errorf("%d results saved from bad answers", n)
	}

	// The simulator is down: 503, retryable, nothing saved.
	stub.srv.Close()
	r := c.analyze(id, "FIFO")
	if r.Status != 503 || r.errCode() != "analysis_unavailable" || r.Header.Get("Retry-After") == "" {
		t.Errorf("service down: %d %s", r.Status, r.Raw)
	}
	if n := rowCount(t, c.pool, `SELECT count(*) FROM scenario_results`); n != 0 {
		t.Errorf("%d results saved", n)
	}
}

// The largest answer the simulator can give (analysis-service/tests/test_simulation_limits.py pins it at 73% of the
// client's cap) passes through the API, is stored byte for byte, and reads back with a matching hash. One over the
// cap is refused.
func TestLargeSimulationAnswer(t *testing.T) {
	stub := newSimStub(t)
	c := newScenarioAPI(t, stub.srv.URL, scenario.Limits{})
	smallNetwork(t, c.pool, 3, 5)
	id, _ := c.newScenario("large", 1)
	const size = 12_200_000 // the measured worst case was 12,180,233 bytes
	stub.set(func(s *simStub) {
		s.answerFn = func(_ int, st string, seed int64) string { return simAnswer(st, seed, size) }
	})
	r := c.mustStatus(c.analyze(id, "FIFO"), 201)
	sim := simulationOf(t, r)
	if len(sim) < size || sha256Hex(sim) != r.str("result_hash") {
		t.Fatalf("simulation: %d bytes, hash %s vs %s", len(sim), sha256Hex(sim), r.str("result_hash"))
	}
	var stored int
	if err := c.pool.QueryRow(context.Background(), `SELECT octet_length(result_bytes) FROM scenario_results WHERE id = $1`, r.str("result_id")).Scan(&stored); err != nil || stored != len(sim) {
		t.Errorf("stored %d bytes (%v), simulation %d", stored, err, len(sim))
	}
	g := c.mustStatus(c.do("GET", "/api/v1/scenarios/"+id+"?strategy=FIFO", nil, nil), 200)
	if got := simulationOf(t, g); string(got) != string(sim) {
		t.Error("the stored result reads back differently")
	}
	m := g.Body["results"].([]any)[0].(map[string]any)["metrics"].(map[string]any)
	if m["baseline"] == nil || m["disrupted"] == nil || m["affected"] == nil {
		t.Errorf("metrics: %v", m)
	}

	stub.set(func(s *simStub) {
		s.answerFn = func(_ int, st string, seed int64) string { return simAnswer(st, seed, 16<<20) }
	})
	if e := c.analyze(id, "PRIORITY"); e.Status != 502 || e.errCode() != "analysis_error" {
		t.Errorf("over the cap: %d", e.Status)
	}
	if n := rowCount(t, c.pool, `SELECT count(*) FROM scenario_results WHERE strategy = 'PRIORITY'`); n != 0 {
		t.Errorf("%d results", n)
	}
}
