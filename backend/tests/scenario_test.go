package tests

// Phase 6, Stop B: snapshots and scenarios in the API and the database. Invariants S3 (immutable), S12 and S13
// (limits, cap), the 429 on too many simulations, and the creation, listing and reading of scenarios. Tests that
// need the real Python simulator (S1, S5, S11, S6) are in scenario_real_test.go and need ANALYSIS_TEST_URL.

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/clearset/backend/internal/scenario"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ---------- creation and reading ----------

func TestScenarioCreateAndRead(t *testing.T) {
	stub := newSimStub(t)
	c := newScenarioAPI(t, stub.srv.URL, scenario.Limits{})
	banks, payments := smallNetwork(t, c.pool, 5, 21)
	before := rowCount(t, c.pool, `SELECT count(*) FROM payments`)

	r := c.mustStatus(c.createScenario("  First scenario  ", 7, map[string]any{"horizon_slots": 6, "slot_minutes": 30}), 201)
	id := r.str("id")
	if r.str("name") != "First scenario" || r.Body["seed"].(float64) != 7 || r.Body["horizon_slots"].(float64) != 6 ||
		r.Body["slot_minutes"].(float64) != 30 || r.Body["config_locked"] != false || r.str("disclaimer") == "" {
		t.Errorf("scenario: %s", r.Raw)
	}
	if r.Header.Get("Location") != "/api/v1/scenarios/"+id {
		t.Errorf("Location = %q", r.Header.Get("Location"))
	}
	snap := r.Body["snapshot"].(map[string]any)
	if snap["bank_count"].(float64) != float64(len(banks)) || len(snap["sha256"].(string)) != 64 {
		t.Errorf("snapshot info: %v", snap)
	}

	// The stored bytes are the snapshot, and their hash is the one the API reports.
	var content []byte
	var hash string
	if err := c.pool.QueryRow(context.Background(), `SELECT content, content_sha256 FROM snapshots WHERE id = $1`, snap["id"]).Scan(&content, &hash); err != nil {
		t.Fatal(err)
	}
	if hash != snap["sha256"] || sha256Hex(content) != hash || int(snap["size_bytes"].(float64)) != len(content) {
		t.Errorf("stored hash %s, reported %v, bytes hash %s", hash, snap["sha256"], sha256Hex(content))
	}
	var stored struct {
		Version  int `json:"snapshot_version"`
		Banks    []struct{ ID string }
		Payments []struct{ ID, Status string }
	}
	if err := json.Unmarshal(content, &stored); err != nil {
		t.Fatal(err)
	}
	statuses := map[string]int{}
	for _, p := range stored.Payments {
		statuses[p.Status]++
	}
	// 21 payments: i%7==3 DELAYED (3), i%7==5 HELD (3), the rest QUEUED (15). All are open statuses.
	if stored.Version != 1 || len(stored.Banks) != len(banks) || len(stored.Payments) != len(payments) ||
		statuses["QUEUED"] != 15 || statuses["DELAYED"] != 3 || statuses["HELD"] != 3 {
		t.Errorf("content: %d banks, %d payments %v", len(stored.Banks), len(stored.Payments), statuses)
	}
	if n := rowCount(t, c.pool, `SELECT count(*) FROM payments`); n != before {
		t.Errorf("payments changed: %d -> %d", before, n)
	}

	// Read back, list, and the audit trail.
	g := c.mustStatus(c.do("GET", "/api/v1/scenarios/"+id, nil, nil), 200)
	if g.str("id") != id || len(g.Body["disruptions"].([]any)) != 0 {
		t.Errorf("get: %s", g.Raw)
	}
	if _, ok := g.Body["results"]; ok {
		t.Error("a scenario without results has a results field")
	}
	if n := rowCount(t, c.pool, `SELECT count(*) FROM audit_events WHERE action = 'SCENARIO_CREATED' AND entity_id = $1`, id); n != 1 {
		t.Errorf("%d SCENARIO_CREATED events", n)
	}
	for _, p := range []string{"/api/v1/scenarios/00000000-0000-0000-0000-000000000001", "/api/v1/scenarios/00000000-0000-0000-0000-000000000001?strategy=FIFO"} {
		if e := c.mustStatus(c.do("GET", p, nil, nil), 404).errCode(); e != "scenario_not_found" {
			t.Errorf("%s: %s", p, e)
		}
	}
	c.mustStatus(c.do("GET", "/api/v1/scenarios/"+id+"?strategy=FIFO", nil, nil), 404) // no result yet
	if e := c.do("GET", "/api/v1/scenarios/"+id+"?strategy=CP_SAT", nil, nil); e.Status != 400 {
		t.Errorf("strategy CP_SAT: %d", e.Status)
	}
	c.mustStatus(c.do("GET", "/api/v1/scenarios/not-a-uuid", nil, nil), 400)

	// Paging: newest first, no duplicates.
	id2, _ := c.newScenario("Second", 1)
	id3, _ := c.newScenario("Third", 2)
	p1 := c.mustStatus(c.do("GET", "/api/v1/scenarios?limit=2", nil, nil), 200)
	if d := p1.data(); len(d) != 2 || d[0]["id"] != id3 || d[1]["id"] != id2 || p1.nextCursor() == "" {
		t.Errorf("page 1: %s", p1.Raw)
	}
	p2 := c.mustStatus(c.do("GET", "/api/v1/scenarios?limit=2&cursor="+p1.nextCursor(), nil, nil), 200)
	if d := p2.data(); len(d) != 1 || d[0]["id"] != id || p2.nextCursor() != "" {
		t.Errorf("page 2: %s", p2.Raw)
	}
	c.mustStatus(c.do("GET", "/api/v1/scenarios?cursor=junk", nil, nil), 400)
	c.mustStatus(c.do("GET", "/api/v1/scenarios?status=x", nil, nil), 400)
}

func TestScenarioCreateValidation(t *testing.T) {
	stub := newSimStub(t)
	c := newScenarioAPI(t, stub.srv.URL, scenario.Limits{})
	smallNetwork(t, c.pool, 3, 3)
	long := strings.Repeat("x", 201)
	cases := []struct {
		name  string
		body  any
		field string
	}{
		{"missing seed", map[string]any{"name": "x"}, "seed"},
		{"negative seed", map[string]any{"name": "x", "seed": -1}, "seed"},
		{"fractional seed", map[string]any{"name": "x", "seed": 1.5}, "seed"},
		{"blank name", map[string]any{"name": "  ", "seed": 1}, "name"},
		{"long name", map[string]any{"name": long, "seed": 1}, "name"},
		{"control character", map[string]any{"name": "a\u0007b", "seed": 1}, "name"},
		{"horizon 0", map[string]any{"name": "x", "seed": 1, "horizon_slots": 0}, "horizon_slots"},
		{"horizon 51", map[string]any{"name": "x", "seed": 1, "horizon_slots": 51}, "horizon_slots"},
		{"slot 0", map[string]any{"name": "x", "seed": 1, "slot_minutes": 0}, "slot_minutes"},
		{"slot 1441", map[string]any{"name": "x", "seed": 1, "slot_minutes": 1441}, "slot_minutes"},
		{"snapshot id", map[string]any{"name": "x", "seed": 1, "base_snapshot_id": "nope"}, "base_snapshot_id"},
		{"unknown field", map[string]any{"name": "x", "seed": 1, "banks": 5}, "banks"},
	}
	for _, tc := range cases {
		r := c.do("POST", "/api/v1/scenarios", tc.body, nil)
		if r.Status != 400 || len(r.fieldErrors()) == 0 || r.fieldErrors()[0] != tc.field {
			t.Errorf("%s: %d %s", tc.name, r.Status, r.Raw)
		}
	}
	if e := c.do("POST", "/api/v1/scenarios", "{", nil); e.Status != 400 {
		t.Errorf("malformed: %d", e.Status)
	}
	if n := rowCount(t, c.pool, `SELECT (SELECT count(*) FROM snapshots) + (SELECT count(*) FROM scenarios)`); n != 0 {
		t.Errorf("%d rows written by rejected requests", n)
	}
	// Boundaries are accepted.
	c.mustStatus(c.createScenario("edge", 0, map[string]any{"horizon_slots": 50, "slot_minutes": 1440}), 201)
	c.mustStatus(c.createScenario(strings.Repeat("x", 200), 9223372036854775807, map[string]any{"horizon_slots": 1, "slot_minutes": 1}), 201)
}

// A scenario can reuse a stored snapshot: the same bytes, whatever happened to the network since.
func TestScenarioReusesAStoredSnapshot(t *testing.T) {
	stub := newSimStub(t)
	c := newScenarioAPI(t, stub.srv.URL, scenario.Limits{})
	banks, _ := smallNetwork(t, c.pool, 4, 8)
	first := c.mustStatus(c.createScenario("one", 1, nil), 201)
	snap := first.Body["snapshot"].(map[string]any)

	// The network changes: new bank, new payment, a balance moves.
	nb, _ := simBank(t, c.pool, 777)
	queuedPayment(t, c.pool, banks[0], nb, 50)
	if _, err := c.pool.Exec(context.Background(), `UPDATE payments SET status = 'REJECTED', status_reason = 'SIMULATED_TEST' WHERE external_ref = 'SIM-P6-000'`); err != nil {
		t.Fatal(err)
	}

	second := c.mustStatus(c.createScenario("two", 2, map[string]any{"base_snapshot_id": strings.ToUpper(snap["id"].(string))}), 201)
	if second.Body["snapshot"].(map[string]any)["sha256"] != snap["sha256"] || second.Body["snapshot"].(map[string]any)["id"] != snap["id"] {
		t.Errorf("reused snapshot differs: %v", second.Body["snapshot"])
	}
	if n := rowCount(t, c.pool, `SELECT count(*) FROM snapshots`); n != 1 {
		t.Errorf("%d snapshots, want 1", n)
	}
	third := c.mustStatus(c.createScenario("three", 3, nil), 201)
	if third.Body["snapshot"].(map[string]any)["sha256"] == snap["sha256"] {
		t.Error("a new snapshot of a changed network has the old hash")
	}
	if e := c.do("POST", "/api/v1/scenarios", map[string]any{"name": "x", "seed": 1, "base_snapshot_id": "00000000-0000-0000-0000-000000000009"}, nil); e.Status != 404 || e.errCode() != "snapshot_not_found" {
		t.Errorf("unknown snapshot: %d %s", e.Status, e.Raw)
	}
}

// ---------- S3: immutable ----------

func pgErr(t *testing.T, err error) *pgconn.PgError {
	t.Helper()
	var e *pgconn.PgError
	if !errors.As(err, &e) {
		t.Fatalf("not a PostgreSQL error: %v", err)
	}
	return e
}

const emptySnapshot = `{"snapshot_version":1,"as_of":"2026-12-18T00:00:00Z","currency":"INR","banks":[],"balances":[],"payments":[]}`

func rawSnapshot(t *testing.T, pool *pgxpool.Pool, content string) string {
	t.Helper()
	var id string
	if err := pool.QueryRow(context.Background(), `INSERT INTO snapshots (as_of, bank_count, payment_count, content, content_sha256)
		VALUES (now(), 0, 0, $1::bytea, $2) RETURNING id`, []byte(content), sha256Hex([]byte(content))).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func rawScenario(t *testing.T, pool *pgxpool.Pool, snapshotID string) (id, configHash string) {
	t.Helper()
	if err := pool.QueryRow(context.Background(), `INSERT INTO scenarios (name, base_snapshot_id, seed) VALUES ('raw', $1, 1)
		RETURNING id, scenario_config_sha256(disruption_config)`, snapshotID).Scan(&id, &configHash); err != nil {
		t.Fatal(err)
	}
	return id, configHash
}

func rawResult(pool *pgxpool.Pool, scenarioID, configHash string, bytes []byte, hash string) error {
	_, err := pool.Exec(context.Background(), `INSERT INTO scenario_results (scenario_id, strategy, metrics_json, engine_version, result_bytes, result_hash, config_sha256)
		VALUES ($1, 'FIFO', '{}', 'raw-1', $2, $3, $4)`, scenarioID, bytes, hash, configHash)
	return err
}

func TestS3SnapshotsScenariosAndResultsAreImmutable(t *testing.T) {
	_, pool := freshDB(t)
	ctx := context.Background()
	snapID := rawSnapshot(t, pool, emptySnapshot)
	scenID, cfgHash := rawScenario(t, pool, snapID)
	body := []byte(`{"engine_version":"raw-1","disclaimer":"x"}`)
	if err := rawResult(pool, scenID, cfgHash, body, sha256Hex(body)); err != nil {
		t.Fatal(err)
	}

	appendOnly := func(what, sql string, args ...any) {
		t.Helper()
		_, err := pool.Exec(ctx, sql, args...)
		if e := pgErr(t, err); e.Hint != "append_only_violation" {
			t.Errorf("%s: %v (hint %q)", what, err, e.Hint)
		}
	}
	appendOnly("UPDATE snapshots", `UPDATE snapshots SET as_of = now()`)
	appendOnly("UPDATE snapshots content", `UPDATE snapshots SET content = $1`, []byte(emptySnapshot))
	appendOnly("DELETE snapshots", `DELETE FROM snapshots`)
	appendOnly("TRUNCATE snapshots", `TRUNCATE snapshots CASCADE`)
	appendOnly("UPDATE scenario_results", `UPDATE scenario_results SET strategy = 'PRIORITY'`)
	appendOnly("UPDATE scenario_results bytes", `UPDATE scenario_results SET result_bytes = $1`, body)
	appendOnly("DELETE scenario_results", `DELETE FROM scenario_results`)
	appendOnly("TRUNCATE scenario_results", `TRUNCATE scenario_results`)
	appendOnly("DELETE scenarios", `DELETE FROM scenarios`)
	appendOnly("TRUNCATE scenarios", `TRUNCATE scenarios CASCADE`)
	appendOnly("UPDATE scenarios name", `UPDATE scenarios SET name = 'renamed'`)
	appendOnly("UPDATE scenarios seed", `UPDATE scenarios SET seed = 2`)
	appendOnly("UPDATE scenarios snapshot", `UPDATE scenarios SET base_snapshot_id = $1`, rawSnapshot(t, pool, strings.Replace(emptySnapshot, "2026", "2027", 1)))
	appendOnly("UPDATE scenarios horizon", `UPDATE scenarios SET horizon_slots = 3`)

	// A wrong hash, wrong counts, wrong size or an unparsable body are refused at insert.
	insert := func(content []byte, hash string, banks, payments int) error {
		_, err := pool.Exec(ctx, `INSERT INTO snapshots (as_of, bank_count, payment_count, content, content_sha256) VALUES (now(), $3, $4, $1, $2)`,
			content, hash, banks, payments)
		return err
	}
	want := func(what string, err error, constraint string) {
		t.Helper()
		if e := pgErr(t, err); e.ConstraintName != constraint {
			t.Errorf("%s: constraint %q (%v), want %s", what, e.ConstraintName, err, constraint)
		}
	}
	want("wrong hash", insert([]byte(emptySnapshot), sha256Hex([]byte("other")), 0, 0), "snapshots_hash_matches")
	want("upper-case hash", insert([]byte(emptySnapshot), strings.ToUpper(sha256Hex([]byte(emptySnapshot))), 0, 0), "snapshots_hash_matches")
	want("wrong counts", insert([]byte(emptySnapshot), sha256Hex([]byte(emptySnapshot)), 1, 0), "snapshots_content_shape")
	notV1 := strings.Replace(emptySnapshot, `"snapshot_version":1`, `"snapshot_version":2`, 1)
	want("version 2", insert([]byte(notV1), sha256Hex([]byte(notV1)), 0, 0), "snapshots_content_shape")
	if err := insert([]byte(""), sha256Hex(nil), 0, 0); err == nil {
		t.Error("an empty snapshot was accepted") // the trigger refuses it before the size check is reached
	}
	big := []byte(`{"snapshot_version":1,"banks":[],"payments":[],"pad":"` + strings.Repeat("x", 4<<20) + `"}`)
	want("over 4 MiB", insert(big, sha256Hex(big), 0, 0), "snapshots_size")
	if _, err := pool.Exec(ctx, `INSERT INTO snapshots (as_of, bank_count, payment_count, content, content_sha256) VALUES (now(), 0, 0, $1, $2)`,
		[]byte("not json"), sha256Hex([]byte("not json"))); err == nil {
		t.Error("a snapshot that is not JSON was accepted")
	}
	// a result with a wrong hash, and one computed from another config
	want("result wrong hash", rawResult(pool, scenID, cfgHash, body, sha256Hex([]byte("other"))), "scenario_results_hash_matches")
	want("result stale config", rawResult(pool, scenID, strings.Repeat("0", 64), body, sha256Hex(body)), "scenario_result_config_changed")
	// (a malformed config hash cannot equal the scenario's, so the trigger, which runs first, refuses it)
	want("result bad config format", rawResult(pool, scenID, "abc", body, sha256Hex(body)), "scenario_result_config_changed")
}
