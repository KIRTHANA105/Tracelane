package tests

// Helpers for the Phase 6 tests (scenarios, snapshots, simulation). Each test gets a database of its own
// (created from the migrations, dropped at the end): a snapshot holds every bank and open payment, and the
// shared clearset_test database holds thousands of leftovers from other tests.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/clearset/backend/internal/analysis"
	"github.com/clearset/backend/internal/batch"
	"github.com/clearset/backend/internal/db"
	"github.com/clearset/backend/internal/httpapi"
	"github.com/clearset/backend/internal/scenario"
	"github.com/jackc/pgx/v5/pgxpool"
)

// realAnalysisURL is the real Python service (see analysis_real_test.go), or the test is skipped.
func realAnalysisURL(t *testing.T) string {
	t.Helper()
	u := os.Getenv("ANALYSIS_TEST_URL")
	if u == "" {
		t.Skip("ANALYSIS_TEST_URL not set")
	}
	return u
}

func dsnFor(t *testing.T, database string) string {
	t.Helper()
	u, err := url.Parse(testDatabaseURL(t))
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + database
	return u.String()
}

// adminPool connects to the test database server, to create and drop databases.
func adminPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), testDatabaseURL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func randomName() string {
	b := make([]byte, 5)
	_, _ = rand.Read(b)
	return "clearset_p6_" + hex.EncodeToString(b) + "_test" // must end in _test (testDatabaseURL's rule)
}

// dropAtEnd drops a database created by a test, closing every connection to it first.
func dropAtEnd(t *testing.T, admin *pgxpool.Pool, name string) {
	t.Cleanup(func() {
		if _, err := admin.Exec(context.Background(), `DROP DATABASE IF EXISTS `+name+` WITH (FORCE)`); err != nil {
			t.Errorf("drop %s: %v", name, err)
		}
	})
}

// freshDB creates an empty, fully migrated database and returns a pool on it.
func freshDB(t *testing.T) (name string, pool *pgxpool.Pool) {
	t.Helper()
	admin := adminPool(t)
	name = randomName()
	if _, err := admin.Exec(context.Background(), `CREATE DATABASE `+name); err != nil {
		t.Fatal(err)
	}
	dropAtEnd(t, admin, name)
	dsn := dsnFor(t, name)
	if err := db.MigrateUp(dsn); err != nil {
		t.Fatalf("migrate %s: %v", name, err)
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close) // runs before the drop
	return name, pool
}

// copyDB creates a database from a template (the template must have no open connections).
func copyDB(t *testing.T, template string) (name string, pool *pgxpool.Pool) {
	t.Helper()
	admin := adminPool(t)
	name = randomName()
	if _, err := admin.Exec(context.Background(), `CREATE DATABASE `+name+` TEMPLATE `+template); err != nil {
		t.Fatalf("copy %s: %v", template, err)
	}
	dropAtEnd(t, admin, name)
	pool, err := pgxpool.New(context.Background(), dsnFor(t, name))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return name, pool
}

// scenarioRouter is the API on pool with its own batch runner and an analysis client for serviceURL.
func scenarioRouter(t *testing.T, pool *pgxpool.Pool, serviceURL string, limits scenario.Limits, tune func(*analysis.Client)) http.Handler {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	runner := batch.NewRunner(pool, logger, batch.RunnerConfig{})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := runner.Shutdown(ctx); err != nil {
			t.Errorf("runner shutdown: %v", err)
		}
	})
	client := analysis.NewClient(serviceURL, logger)
	if tune != nil {
		tune(client)
	}
	return httpapi.NewRouter(logger, nil, pool, httpapi.Options{Runner: runner, Analysis: client, Scenario: limits})
}

func newScenarioAPIOn(t *testing.T, pool *pgxpool.Pool, serviceURL string, limits scenario.Limits) *apiClient {
	t.Helper()
	srv := httptest.NewServer(scenarioRouter(t, pool, serviceURL, limits, nil))
	t.Cleanup(srv.Close)
	return &apiClient{t: t, base: srv.URL, pool: pool}
}

// newScenarioAPI is an API on a database of its own.
func newScenarioAPI(t *testing.T, serviceURL string, limits scenario.Limits) *apiClient {
	t.Helper()
	_, pool := freshDB(t)
	return newScenarioAPIOn(t, pool, serviceURL, limits)
}

// ---- a stand-in for the simulator ---------------------------------------------------

// simStub answers /v1/simulate and /v1/validate like the Python service would, but under the test's control:
// it can block a call until released, count calls in flight, change its answer, or refuse.
type simStub struct {
	srv *httptest.Server

	mu       sync.Mutex
	answerFn func(call int, strategy string, seed int64) string // body for /v1/simulate
	refuse   string                                             // if set: 422 with this error JSON
	simGate  chan struct{}                                      // /v1/simulate waits for it to be closed
	valGate  chan struct{}
	simCalls int
	valCalls int
	inSim    atomic.Int32
	inVal    atomic.Int32
}

// simAnswer is the smallest answer the API accepts as a simulation.
func simAnswer(strategy string, seed int64, padding int) string {
	pad := ""
	if padding > 0 {
		pad = `,"padding":"` + strings.Repeat("x", padding) + `"`
	}
	return fmt.Sprintf(`{"engine_version":"stub-1","label":"SIMULATION_CONFIRMED","disclaimer":"Simulated result (stub).",`+
		`"strategy":%q,"seed":%d,"baseline":{"metrics":{"settled_count":1}},"disrupted":{"metrics":{"settled_count":1}},`+
		`"affected":{"summary":{"count":0}}%s}`, strategy, seed, pad)
}

func newSimStub(t *testing.T) *simStub {
	t.Helper()
	s := &simStub{answerFn: func(_ int, strategy string, seed int64) string { return simAnswer(strategy, seed, 0) }}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Strategy string `json:"strategy"`
			Seed     int64  `json:"seed"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		s.mu.Lock()
		refuse := s.refuse
		var gate chan struct{}
		var call int
		switch r.URL.Path {
		case "/v1/simulate":
			s.simCalls++
			call, gate = s.simCalls, s.simGate
		case "/v1/validate":
			s.valCalls++
			call, gate = s.valCalls, s.valGate
		}
		answer := s.answerFn
		s.mu.Unlock()

		counter := &s.inSim
		if r.URL.Path == "/v1/validate" {
			counter = &s.inVal
		}
		counter.Add(1)
		defer counter.Add(-1)
		if gate != nil {
			select {
			case <-gate:
			case <-r.Context().Done():
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		if refuse != "" {
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = io.WriteString(w, refuse)
			return
		}
		if r.URL.Path == "/v1/validate" {
			_, _ = io.WriteString(w, `{"valid":true,"engine_version":"stub-1","disclaimer":"Simulated (stub).","disruptions":[]}`)
			return
		}
		_, _ = io.WriteString(w, answer(call, req.Strategy, req.Seed))
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *simStub) set(f func(*simStub)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f(s)
}

func (s *simStub) calls() (sim, val int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.simCalls, s.valCalls
}

// waitInFlight waits until n simulate calls are blocked in the stub.
func (s *simStub) waitInFlight(t *testing.T, n int32) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if s.inSim.Load() >= n {
			return
		}
	}
	t.Fatalf("only %d simulate calls reached the stub, want %d", s.inSim.Load(), n)
}

// ---- seeded networks ----------------------------------------------------------------

// scenarioTables are the only tables a scenario may change (S1).
var scenarioTables = map[string]bool{"snapshots": true, "scenarios": true, "scenario_results": true, "audit_events": true}

// rowCount counts rows with the given SQL, failing the test on error.
func rowCount(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) int {
	t.Helper()
	return countRows(t, pool, sql, args...)
}

// createScenario posts a scenario and returns its id.
func (c *apiClient) createScenario(name string, seed int64, extra map[string]any) response {
	c.t.Helper()
	body := map[string]any{"name": name, "seed": seed}
	for k, v := range extra {
		body[k] = v
	}
	return c.do("POST", "/api/v1/scenarios", body, nil)
}

func (c *apiClient) newScenario(name string, seed int64) (id, snapshotID string) {
	c.t.Helper()
	r := c.mustStatus(c.createScenario(name, seed, nil), 201)
	return r.str("id"), r.Body["snapshot"].(map[string]any)["id"].(string)
}

func (c *apiClient) addDisruption(id string, d map[string]any) response {
	c.t.Helper()
	return c.do("POST", "/api/v1/scenarios/"+id+"/disruptions", d, nil)
}

func (c *apiClient) analyze(id, strategy string) response {
	c.t.Helper()
	return c.do("POST", "/api/v1/scenarios/"+id+"/analyze", map[string]any{"strategy": strategy}, nil)
}

// simulationOf returns the bytes of the "simulation" value of an analyze response, or of
// result.simulation in a GET with ?strategy=.
func simulationOf(t *testing.T, r response) json.RawMessage {
	t.Helper()
	var top struct {
		Simulation json.RawMessage `json:"simulation"`
		Result     struct {
			Simulation json.RawMessage `json:"simulation"`
		} `json:"result"`
	}
	if err := json.Unmarshal(r.Raw, &top); err != nil {
		t.Fatal(err)
	}
	if len(top.Simulation) > 0 {
		return top.Simulation
	}
	return top.Result.Simulation
}

// paySpec describes one seeded payment.
type paySpec struct {
	Payer, Payee string
	Amount       int64
	Priority     int
	Deadline     *time.Time
	CreatedAt    time.Time
	Status       string // QUEUED (default), DELAYED, HELD or VALIDATED
}

// insertPayment creates a payment with the given creation time (in the past, so that payments made later by
// the API are newer) and moves it RECEIVED -> VALIDATED -> its status, the way the state machine allows.
func insertPayment(t *testing.T, pool *pgxpool.Pool, ref string, p paySpec) string {
	t.Helper()
	ctx := context.Background()
	if p.Priority == 0 {
		p.Priority = 3
	}
	var id string
	if err := pool.QueryRow(ctx, `INSERT INTO payments (external_ref, payer_bank_id, payee_bank_id, amount_minor, currency, priority, deadline_at, created_at)
		VALUES ($1, $2, $3, $4, 'INR', $5, $6, $7) RETURNING id`, ref, p.Payer, p.Payee, p.Amount, p.Priority, p.Deadline, p.CreatedAt).Scan(&id); err != nil {
		t.Fatal(err)
	}
	steps := []string{"VALIDATED"}
	switch p.Status {
	case "", "QUEUED":
		steps = append(steps, "QUEUED")
	case "DELAYED", "HELD":
		steps = append(steps, "QUEUED", p.Status)
	case "VALIDATED":
	default:
		t.Fatalf("insertPayment: status %s", p.Status)
	}
	for _, s := range steps {
		reason := any(nil)
		if s == "DELAYED" || s == "HELD" {
			reason = "SIMULATED_TEST: seeded as " + s
		}
		if _, err := pool.Exec(ctx, `UPDATE payments SET status = $2, status_reason = $3 WHERE id = $1`, id, s, reason); err != nil {
			t.Fatal(err)
		}
	}
	return id
}

// smallNetwork seeds nBanks funded banks and a ring of payments between them: enough for a snapshot that
// has banks, balances and open payments in several statuses. Returns bank ids and payment ids.
func smallNetwork(t *testing.T, pool *pgxpool.Pool, nBanks, nPayments int) (banks, payments []string) {
	t.Helper()
	for i := range nBanks {
		b, _ := simBank(t, pool, int64(2_000+500*i))
		banks = append(banks, b)
	}
	base := time.Now().Add(-2 * time.Hour)
	for i := range nPayments {
		status := "QUEUED"
		switch i % 7 {
		case 3:
			status = "DELAYED"
		case 5:
			status = "HELD"
		}
		dl := base.Add(5 * time.Hour)
		payments = append(payments, insertPayment(t, pool, fmt.Sprintf("SIM-P6-%03d", i), paySpec{
			Payer: banks[i%nBanks], Payee: banks[(i+1+i%2)%nBanks], Amount: int64(300 + 40*i%900), Priority: 1 + i%5,
			Deadline: &dl, CreatedAt: base.Add(time.Duration(i) * time.Second), Status: status}))
	}
	return banks, payments
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
