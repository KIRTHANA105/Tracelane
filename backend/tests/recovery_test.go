package tests

// Phase 7 Stop B: recovery optimization through the API (docs/phase7-plan.md).
// R14 all-or-none storage, R11 baseline unchanged, R16 429 at capacity, S14 optimizer schedule replayed through
// the real SettleOne. Runs on the existing TEST_DATABASE_URL database only (no databases created or dropped).

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/clearset/backend/internal/scenario"
	"github.com/jackc/pgx/v5/pgxpool"
)

// recoverStub answers /v1/recover (and /v1/validate) with the smallest answer the API accepts, optionally
// blocking until gate is closed.
type recoverStub struct {
	srv      *httptest.Server
	gate     chan struct{}
	inFlight atomic.Int32
	calls    atomic.Int32
}

func recoverAnswer(seed int64) string {
	var blocks []string
	for _, s := range []string{"FIFO", "PRIORITY", "FEASIBLE_FIRST", "CP_SAT"} {
		blocks = append(blocks, fmt.Sprintf(`{"strategy":%q,"outcome":"COMPLETED","requirements_met":true,`+
			`"objective":{"total":1},"metrics":{"settled_count":1}}`, s))
	}
	return fmt.Sprintf(`{"result":{"engine_version":"stub-rec","label":"SIMULATED_RECOVERY_PLAN","disclaimer":"Simulated (stub).","problem":{"sha256":%q,"seed":%d},`+
		`"strategies":[%s],"comparison":{"rows":[]}},"timing":{"wall_ms":{"FIFO":1,"PRIORITY":1,"FEASIBLE_FIRST":1,"CP_SAT":7}}}`,
		strings.Repeat("a", 64), seed, strings.Join(blocks, ","))
}

func newRecoverStub(t *testing.T, gate chan struct{}) *recoverStub {
	s := &recoverStub{gate: gate}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Seed int64 `json:"seed"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/v1/recover" {
			_, _ = io.WriteString(w, `{"valid":true,"engine_version":"stub","disclaimer":"Simulated (stub).","disruptions":[]}`)
			return
		}
		s.calls.Add(1)
		s.inFlight.Add(1)
		defer s.inFlight.Add(-1)
		if s.gate != nil {
			select {
			case <-s.gate:
			case <-r.Context().Done():
				return
			}
		}
		_, _ = io.WriteString(w, recoverAnswer(req.Seed))
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func runRows(t *testing.T, pool *pgxpool.Pool, runID string) int {
	return rowCount(t, pool, `SELECT count(*) FROM scenario_results WHERE run_id = $1`, runID)
}

func TestR14RecoveryRunsAreStoredAllOrNone(t *testing.T) {
	pool := migratedPool(t)
	stub := newRecoverStub(t, nil)
	c := newScenarioAPIOn(t, pool, stub.srv.URL, scenario.Limits{})
	smallNetwork(t, pool, 3, 4)
	id, _ := c.newScenario("r14", 14)

	r := c.do("POST", "/api/v1/scenarios/"+id+"/optimize", map[string]any{}, nil)
	if r.Status != 201 || r.Body["saved"] != true {
		t.Fatalf("optimize: %d %s", r.Status, r.Raw)
	}
	runID := r.Body["run_id"].(string)
	if n := runRows(t, pool, runID); n != 4 {
		t.Fatalf("run %s has %d rows, want 4", runID, n)
	}
	// Same config again: replay, nothing new saved.
	r2 := c.do("POST", "/api/v1/scenarios/"+id+"/optimize", map[string]any{}, nil)
	if r2.Status != 200 || r2.Body["saved"] != false || r2.Body["run_id"] != runID {
		t.Fatalf("replay: %d %s", r2.Status, r2.Raw)
	}
	// CP_SAT through analyze is the same operation (alias): same run.
	r3 := c.do("POST", "/api/v1/scenarios/"+id+"/analyze", map[string]any{"strategy": "cp_sat"}, nil)
	if r3.Status != 200 || r3.Body["run_id"] != runID {
		t.Fatalf("analyze CP_SAT: %d %s", r3.Status, r3.Raw)
	}
	// Comparison returns the stored bytes byte-for-byte.
	cmp := c.do("GET", "/api/v1/scenarios/"+id+"/comparison", nil, nil)
	if cmp.Status != 200 || cmp.Body["run_id"] != runID || !bytes.Contains(cmp.Raw, []byte(`"strategies":[{"strategy":"FIFO"`)) {
		t.Fatalf("comparison: %d %s", cmp.Status, cmp.Raw)
	}

	// The database refuses a partial run at commit (3 of 4 strategies).
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = tx.Exec(ctx, `INSERT INTO scenario_results (scenario_id, strategy, metrics_json, engine_version, result_bytes,
			result_hash, config_sha256, run_id, problem_sha256, recovery_config, recovery_config_sha256, outcome, runtime_ms)
		SELECT scenario_id, strategy, metrics_json, engine_version, result_bytes, result_hash, config_sha256,
			$2::uuid, problem_sha256, recovery_config, recovery_config_sha256, outcome, runtime_ms
		FROM scenario_results WHERE run_id = $1 AND strategy <> 'CP_SAT'`, runID, "00000000-0000-4000-8000-000000000014")
	if err != nil {
		t.Fatalf("insert: %v", err)
	}
	if err := tx.Commit(ctx); err == nil || !strings.Contains(err.Error(), "is incomplete: 3 rows, 3 strategies") {
		t.Fatalf("partial run committed: %v", err)
	}
	// And the all-or-none column check refuses a half-filled recovery row immediately.
	_, err = pool.Exec(ctx, `INSERT INTO scenario_results (scenario_id, strategy, metrics_json, engine_version, result_bytes,
			result_hash, config_sha256, run_id)
		SELECT scenario_id, strategy, metrics_json, engine_version, result_bytes, result_hash, config_sha256, gen_random_uuid()
		FROM scenario_results WHERE run_id = $1 AND strategy = 'FIFO'`, runID)
	if err == nil || !strings.Contains(err.Error(), "scenario_results_recovery_all_or_none") {
		t.Fatalf("half-filled row: %v", err)
	}
	if n := rowCount(t, pool, `SELECT count(*) FROM scenario_results WHERE scenario_id = $1`, id); n != 4 {
		t.Fatalf("scenario has %d result rows, want 4", n)
	}
}

func TestR11OptimizeLeavesBaselineUnchanged(t *testing.T) {
	pool := migratedPool(t)
	stub := newRecoverStub(t, nil)
	c := newScenarioAPIOn(t, pool, stub.srv.URL, scenario.Limits{})
	smallNetwork(t, pool, 3, 4)
	id, _ := c.newScenario("r11", 11)
	before := dbChecksum(t, pool)
	c.mustStatus(c.do("POST", "/api/v1/scenarios/"+id+"/optimize", map[string]any{
		"recovery": map[string]any{"hard_deadlines": true, "slot_capacity": 3},
		"settings": map[string]any{"weights": map[string]any{"unsettled": 500}}}, nil), 201)
	c.mustStatus(c.do("GET", "/api/v1/scenarios/"+id+"/comparison", nil, nil), 200)
	after := dbChecksum(t, pool)
	for table, sum := range before {
		if !scenarioTables[table] && after[table] != sum {
			t.Errorf("table %s changed", table)
		}
	}
	// Bad settings: 400 and nothing saved.
	r := c.do("POST", "/api/v1/scenarios/"+id+"/optimize", map[string]any{"settings": map[string]any{"max_wall_seconds": 60}}, nil)
	if r.Status != 400 || r.errCode() != "validation_failed" {
		t.Fatalf("bad settings: %d %s", r.Status, r.Raw)
	}
}

func TestR16OptimizeAtCapacityGives429(t *testing.T) {
	pool := migratedPool(t)
	gate := make(chan struct{})
	stub := newRecoverStub(t, gate)
	c := newScenarioAPIOn(t, pool, stub.srv.URL, scenario.Limits{MaxConcurrent: 1})
	smallNetwork(t, pool, 3, 4)
	id, _ := c.newScenario("r16", 16)
	done := make(chan response, 1)
	go func() { done <- c.do("POST", "/api/v1/scenarios/"+id+"/optimize", map[string]any{}, nil) }()
	for deadline := time.Now().Add(10 * time.Second); stub.inFlight.Load() < 1; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("first optimize never reached the service")
		}
	}
	r := c.do("POST", "/api/v1/scenarios/"+id+"/optimize", map[string]any{}, nil)
	if r.Status != 429 || r.errCode() != "simulation_capacity_reached" || r.Header.Get("Retry-After") == "" {
		t.Fatalf("second optimize: %d %s", r.Status, r.Raw)
	}
	close(gate)
	if first := <-done; first.Status != 201 {
		t.Fatalf("first optimize: %d %s", first.Status, first.Raw)
	}
	if n := stub.calls.Load(); n != 1 {
		t.Fatalf("service called %d times, want 1", n)
	}
}

// S14: the CP_SAT schedule from the real service, replayed through the real executor in its order, settles every
// scheduled payment, sees the balance the optimizer predicted before each one, and ends at the predicted balances.
func TestS14OptimizerScheduleReplaysThroughSettleOne(t *testing.T) {
	analysisURL := realAnalysisURL(t)
	pool := migratedPool(t)

	funds := []int64{5_000, 0, 1_000, 0}
	banks := make([]string, len(funds))
	for i, f := range funds {
		banks[i], _ = simBank(t, pool, f)
	}
	base := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	type spec struct {
		from, to int
		amount   int64
		priority int
	}
	specs := []spec{{0, 1, 4_000, 3}, {1, 2, 3_500, 1}, {2, 3, 4_000, 2}, {3, 0, 2_000, 4}, {1, 3, 400, 5},
		{0, 2, 700, 2}, {2, 1, 900, 3}, {3, 1, 1_500, 1}, {0, 3, 50_000, 3}, {1, 0, 300, 4}}
	var payments []map[string]any
	for i, s := range specs {
		dl := base.Add(3 * time.Hour)
		created := base.Add(time.Duration(i) * time.Second)
		id := insertPayment(t, pool, fmt.Sprintf("SIM-S14-%s-%02d", uniqueBankCode(), i), paySpec{Payer: banks[s.from],
			Payee: banks[s.to], Amount: s.amount, Priority: s.priority, Deadline: &dl, CreatedAt: created})
		payments = append(payments, map[string]any{"id": id, "external_ref": fmt.Sprintf("S14-%02d", i),
			"payer_bank_id": banks[s.from], "payee_bank_id": banks[s.to], "amount_minor": s.amount, "currency": "INR",
			"priority": s.priority, "status": "QUEUED", "deadline_at": dl.Format(time.RFC3339), "created_at": created.Format(time.RFC3339)})
	}
	var bankJSON, balJSON []map[string]any
	for i, b := range banks {
		bankJSON = append(bankJSON, map[string]any{"id": b, "bank_code": fmt.Sprintf("S14B%d", i), "name": "Simulated S14 Bank", "status": "ACTIVE"})
		balJSON = append(balJSON, map[string]any{"bank_id": b, "currency": "INR", "available_minor": bankBalance(t, pool, b)})
	}
	req := map[string]any{
		"snapshot": map[string]any{"snapshot_version": 1, "as_of": base.Add(time.Hour).Format(time.RFC3339), "currency": "INR",
			"banks": bankJSON, "balances": balJSON, "payments": payments},
		"seed": 14, "horizon_slots": 12, "slot_minutes": 15, "disruptions": []any{},
		"recovery": map[string]any{"dependencies": []any{}, "required": []any{}}, "settings": map[string]any{},
	}
	body, _ := json.Marshal(req)
	resp, err := http.Post(analysisURL+"/v1/recover", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("/v1/recover: %d %s", resp.StatusCode, raw)
	}
	var out struct {
		Result struct {
			Strategies []struct {
				Strategy string `json:"strategy"`
				Outcome  string `json:"outcome"`
				Schedule []struct {
					Seq          int    `json:"seq"`
					PaymentID    string `json:"payment_id"`
					Slot         int    `json:"slot"`
					PayerBalance int64  `json:"payer_balance_before_minor"`
				} `json:"schedule"`
				Unsettled []struct {
					PaymentID string `json:"payment_id"`
				} `json:"unsettled"`
			} `json:"strategies"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	cp := out.Result.Strategies[3]
	if cp.Strategy != "CP_SAT" || (cp.Outcome != "OPTIMAL" && cp.Outcome != "FEASIBLE") || len(cp.Schedule) == 0 {
		t.Fatalf("CP_SAT block: %s %s, %d scheduled", cp.Strategy, cp.Outcome, len(cp.Schedule))
	}
	sched := cp.Schedule
	sort.SliceStable(sched, func(i, j int) bool { return sched[i].Seq < sched[j].Seq })

	// Expected final balances from the plan itself.
	want := map[string]int64{}
	amount := map[string]spec{}
	for i, p := range payments {
		amount[p["id"].(string)] = specs[i]
	}
	for i, b := range banks {
		want[b] = funds[i]
	}
	batch := newBatch(t, pool)
	for _, e := range sched {
		s := amount[e.PaymentID]
		if got := bankBalance(t, pool, banks[s.from]); got != e.PayerBalance {
			t.Errorf("seq %d: payer balance before %d, optimizer said %d", e.Seq, got, e.PayerBalance)
		}
		if a := settleOnce(t, pool, batch, e.PaymentID); a.Result != "SETTLED" {
			t.Fatalf("seq %d payment %s: %s %v", e.Seq, e.PaymentID, a.Result, a.Reason)
		}
		want[banks[s.from]] -= s.amount
		want[banks[s.to]] += s.amount
	}
	for i, b := range banks {
		if got := bankBalance(t, pool, b); got != want[b] {
			t.Errorf("bank %d final balance %d, want %d", i, got, want[b])
		}
	}
	if len(sched)+len(cp.Unsettled) != len(specs) {
		t.Errorf("%d scheduled + %d unsettled != %d payments", len(sched), len(cp.Unsettled), len(specs))
	}
	for _, u := range cp.Unsettled {
		if st, _ := paymentStatus(t, pool, u.PaymentID); st != "QUEUED" {
			t.Errorf("unsettled %s is %s", u.PaymentID, st)
		}
	}
	t.Logf("CP_SAT %s: %d scheduled, %d unsettled, all replayed through SettleOne", cp.Outcome, len(sched), len(cp.Unsettled))
}

func bankBalance(t *testing.T, pool *pgxpool.Pool, bankID string) int64 {
	t.Helper()
	var b int64
	if err := pool.QueryRow(context.Background(), `SELECT available_balance FROM accounts WHERE bank_id = $1 AND currency = 'INR'`,
		bankID).Scan(&b); err != nil {
		t.Fatal(err)
	}
	return b
}
