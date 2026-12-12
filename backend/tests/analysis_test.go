package tests

// Phase 5, Go side of the graph analysis: A2 (never writes), A12 (the
// snapshot is one instant, over the whole network, while batches settle) and
// A13 (a broken analysis service never hangs or leaks). The service is a stub
// here; analysis_real_test.go uses the real one.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/clearset/backend/internal/analysis"
	"github.com/clearset/backend/internal/httpapi"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const stubAnswer = `{"disclaimer":"Potential exposure only (stub).","items":[]}`

// newAnalysisAPI is an API whose analysis client calls url. tune may adjust
// the client's limits.
func newAnalysisAPI(t *testing.T, pool *pgxpool.Pool, url string, tune func(*analysis.Client)) (*apiClient, *lockedBuffer) {
	t.Helper()
	logs := &lockedBuffer{}
	logger := slog.New(slog.NewTextHandler(logs, nil))
	client := analysis.NewClient(url, logger)
	if tune != nil {
		tune(client)
	}
	srv := httptest.NewServer(httpapi.NewRouter(logger, nil, pool, httpapi.Options{Analysis: client}))
	t.Cleanup(srv.Close)
	return &apiClient{t: t, base: srv.URL, pool: pool}, logs
}

type stubCall struct {
	path string
	body struct {
		Snapshot  analysis.Snapshot `json:"snapshot"`
		PaymentID string            `json:"payment_id"`
		BankID    string            `json:"bank_id"`
		MaxDepth  *int              `json:"max_depth"`
	}
}

// stubService answers every call with stubAnswer and records it.
func stubService(t *testing.T) (*httptest.Server, func() stubCall) {
	t.Helper()
	var mu sync.Mutex
	var last stubCall
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		last = stubCall{path: r.URL.Path}
		if err := json.NewDecoder(r.Body).Decode(&last.body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, stubAnswer)
	}))
	t.Cleanup(srv.Close)
	return srv, func() stubCall { mu.Lock(); defer mu.Unlock(); return last }
}

func setPaymentStatus(t *testing.T, pool *pgxpool.Pool, id, status string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `UPDATE payments SET status = $2, status_reason = 'SIMULATED_TEST: set by a test' WHERE id = $1`, id, status); err != nil {
		t.Fatal(err)
	}
}

func analysisPaths(paymentID, bankID string) []string {
	return []string{
		"/api/v1/analysis/network",
		"/api/v1/analysis/network?status=SETTLED&status=REJECTED&status=RECEIVED",
		"/api/v1/analysis/affected-payments?payment_id=" + paymentID,
		"/api/v1/analysis/affected-payments?payment_id=" + paymentID + "&max_depth=2",
		"/api/v1/analysis/banks/" + bankID + "/exposure",
	}
}

func TestAnalysisRequests(t *testing.T) {
	pool := migratedPool(t)
	stub, last := stubService(t)
	c, _ := newAnalysisAPI(t, pool, stub.URL+"/", nil) // a trailing slash in ANALYSIS_URL is fine
	a, _ := simBank(t, pool, 5_000)
	b, _ := simBank(t, pool, 0)
	open := queuedPayment(t, pool, a, b, 1_000)
	failed := queuedPayment(t, pool, a, b, 2_000)
	setPaymentStatus(t, pool, failed, "FAILED")
	rejected := queuedPayment(t, pool, a, b, 3_000)
	setPaymentStatus(t, pool, rejected, "REJECTED")
	var system string
	if err := pool.QueryRow(context.Background(), `SELECT id FROM banks WHERE is_system`).Scan(&system); err != nil {
		t.Fatal(err)
	}
	has := func(call stubCall, id string) bool {
		return slices.ContainsFunc(call.body.Snapshot.Payments, func(p analysis.Payment) bool { return p.ID == id })
	}

	t.Run("network sends open and failed payments, every participant bank, no SIMFUND", func(t *testing.T) {
		r := c.mustStatus(c.do("GET", "/api/v1/analysis/network", nil, nil), 200)
		if string(r.Raw) != stubAnswer {
			t.Errorf("answer was changed: %s", r.Raw)
		}
		call := last()
		if call.path != "/v1/network" || !has(call, open) || !has(call, failed) || has(call, rejected) {
			t.Errorf("path %s, open %v, failed %v, rejected %v", call.path, has(call, open), has(call, failed), has(call, rejected))
		}
		s := call.body.Snapshot
		if s.Version != 1 || s.Currency != "INR" || time.Since(s.AsOf).Abs() > time.Minute {
			t.Errorf("snapshot header %d %s %s", s.Version, s.Currency, s.AsOf)
		}
		if n := countRows(t, pool, `SELECT count(*) FROM banks WHERE NOT is_system`); len(s.Banks) != n {
			t.Errorf("%d banks, want %d", len(s.Banks), n)
		}
		for _, b := range s.Banks {
			if b.ID == system {
				t.Error("the funding source is in the snapshot")
			}
		}
		i := slices.IndexFunc(s.Balances, func(b analysis.Balance) bool { return b.BankID == a })
		if i < 0 || s.Balances[i].AvailableMinor != 5_000 {
			t.Errorf("balance of bank A missing or wrong")
		}
	})
	t.Run("network status adds closed payments", func(t *testing.T) {
		c.mustStatus(c.do("GET", "/api/v1/analysis/network?status=rejected", nil, nil), 200)
		if call := last(); !has(call, rejected) || !has(call, open) || !has(call, failed) {
			t.Error("want open, failed and rejected payments")
		}
	})
	t.Run("affected-payments includes a FAILED trigger, and only open payments besides", func(t *testing.T) {
		c.mustStatus(c.do("GET", "/api/v1/analysis/affected-payments?max_depth=3&payment_id="+strings.ToUpper(failed), nil, nil), 200)
		call := last()
		if call.path != "/v1/affected-payments" || call.body.PaymentID != failed || call.body.MaxDepth == nil || *call.body.MaxDepth != 3 {
			t.Errorf("call %s payment %s depth %v", call.path, call.body.PaymentID, call.body.MaxDepth)
		}
		for _, p := range call.body.Snapshot.Payments {
			if p.ID != failed && !slices.Contains(analysis.OpenStatuses, p.Status) {
				t.Errorf("closed payment %s (%s) sent", p.ID, p.Status)
			}
		}
		if !has(call, failed) || !has(call, open) {
			t.Error("trigger or open payment missing")
		}
	})
	t.Run("exposure", func(t *testing.T) {
		c.mustStatus(c.do("GET", "/api/v1/analysis/banks/"+a+"/exposure", nil, nil), 200)
		if call := last(); call.path != "/v1/bank-exposure" || call.body.BankID != a || has(call, failed) {
			t.Errorf("call %s bank %s", call.path, call.body.BankID)
		}
	})

	const missing = "00000000-0000-4000-8000-000000000000"
	for _, tc := range []struct {
		path, code string
		status     int
	}{
		{"affected-payments", "validation_failed", 400},
		{"affected-payments?payment_id=", "validation_failed", 400},
		{"affected-payments?payment_id=%20", "validation_failed", 400},
		{"affected-payments?payment_id=abc", "validation_failed", 400},
		{"affected-payments?payment_id=" + open + "&max_depth=0", "validation_failed", 400},
		{"affected-payments?payment_id=" + open + "&max_depth=51", "validation_failed", 400},
		{"affected-payments?payment_id=" + open + "&depth=2", "validation_failed", 400},
		{"affected-payments?payment_id=" + missing, "payment_not_found", 404},
		{"affected-payments?payment_id=" + rejected, "payment_not_analyzable", 422},
		{"network?status=LOST", "validation_failed", 400},
		{"network?status=QUEUED", "validation_failed", 400}, // open payments are always there; status cannot filter
		{"network?limit=5", "validation_failed", 400},
		{"banks/abc/exposure", "validation_failed", 400},
		{"banks/" + missing + "/exposure", "bank_not_found", 404},
		{"banks/" + system + "/exposure", "system_bank_not_allowed", 422},
	} {
		r := c.do("GET", "/api/v1/analysis/"+tc.path, nil, nil)
		if r.Status != tc.status || r.errCode() != tc.code {
			t.Errorf("GET %s: %d %s, want %d %s", tc.path, r.Status, r.errCode(), tc.status, tc.code)
		}
	}
}

func TestSnapshotLimits(t *testing.T) {
	pool := migratedPool(t)
	a, _ := simBank(t, pool, 0)
	b, _ := simBank(t, pool, 0)
	queuedPayment(t, pool, a, b, 1)
	queuedPayment(t, pool, a, b, 1)
	read := func(sel analysis.Selection) (s analysis.Snapshot, err error) {
		sel.Statuses = analysis.OpenStatuses
		err = analysis.InSnapshotTx(context.Background(), pool, func(tx pgx.Tx) (err error) {
			s, err = analysis.ReadSnapshot(context.Background(), tx, sel)
			return err
		})
		return s, err
	}
	full, err := read(analysis.Selection{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := read(analysis.Selection{MaxPayments: len(full.Payments), MaxBanks: len(full.Banks)}); err != nil {
		t.Fatalf("exactly at the limits: %v", err)
	}
	_, err = read(analysis.Selection{MaxPayments: len(full.Payments) - 1})
	apiErr(t, err, 422, "network_too_large")
	_, err = read(analysis.Selection{MaxBanks: len(full.Banks) - 1})
	apiErr(t, err, 422, "network_too_large")
}

// ---------- A2: analysis never writes ----------

func TestSnapshotTxRejectsWrites(t *testing.T) {
	pool := migratedPool(t)
	a, _ := simBank(t, pool, 0)
	b, _ := simBank(t, pool, 0)
	p := queuedPayment(t, pool, a, b, 1)
	for _, sql := range []string{
		`UPDATE payments SET status = 'HELD', status_reason = 'x' WHERE id = '` + p + `'`,
		`UPDATE banks SET name = 'changed' WHERE id = '` + a + `'`,
		`INSERT INTO banks (bank_code, name) VALUES ('` + uniqueBankCode() + `', 'Simulated')`,
		`DELETE FROM payments WHERE id = '` + p + `'`,
	} {
		err := analysis.InSnapshotTx(context.Background(), pool, func(tx pgx.Tx) error {
			_, err := tx.Exec(context.Background(), sql)
			return err
		})
		if err == nil || !strings.Contains(err.Error(), "25006") { // read_only_sql_transaction
			t.Errorf("%s: want SQLSTATE 25006, got %v", sql[:20], err)
		}
	}
	if st, _ := paymentStatus(t, pool, p); st != "QUEUED" {
		t.Errorf("payment is %s", st)
	}
}

// dbChecksum fingerprints every row of every table the API writes.
func dbChecksum(t *testing.T, pool *pgxpool.Pool) map[string]string {
	t.Helper()
	ctx := context.Background()
	rows, err := pool.Query(ctx, `SELECT tablename::text FROM pg_tables WHERE schemaname = 'public' ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, tb := range tables {
		var sum string
		if err := pool.QueryRow(ctx, `SELECT count(*) || ':' || COALESCE(md5(string_agg(x::text, '|' ORDER BY x::text)), '') FROM `+
			pgx.Identifier{tb}.Sanitize()+` x`).Scan(&sum); err != nil {
			t.Fatal(err)
		}
		out[tb] = sum
	}
	return out
}

func assertUnchanged(t *testing.T, before, after map[string]string) {
	t.Helper()
	if len(before) < 10 {
		t.Fatalf("only %d tables fingerprinted", len(before))
	}
	for tb, sum := range before {
		if after[tb] != sum {
			t.Errorf("table %s changed: %s -> %s", tb, sum, after[tb])
		}
	}
}

func TestAnalysisNeverWrites(t *testing.T) {
	pool := migratedPool(t)
	stub, _ := stubService(t)
	c, _ := newAnalysisAPI(t, pool, stub.URL, nil)
	a, _ := simBank(t, pool, 1_000)
	b, _ := simBank(t, pool, 0)
	p := queuedPayment(t, pool, a, b, 500)
	before := dbChecksum(t, pool)
	for _, path := range analysisPaths(p, a) {
		c.mustStatus(c.do("GET", path, nil, nil), 200)
	}
	assertUnchanged(t, before, dbChecksum(t, pool))
}

// ---------- A12: the snapshot is one instant ----------

// Deterministic: a payment settles after the snapshot transaction began. The
// snapshot must show neither the new status nor the moved money.
func TestSnapshotIgnoresLaterCommits(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	payer, _ := simBank(t, pool, 1_000)
	payee, _ := simBank(t, pool, 0)
	p := queuedPayment(t, pool, payer, payee, 400)
	err := analysis.InSnapshotTx(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT count(*) FROM payments`); err != nil { // the snapshot is taken here
			return err
		}
		if a := settleOnce(t, pool, newBatch(t, pool), p); a.Result != "SETTLED" {
			t.Fatalf("setup: %+v", a)
		}
		s, err := analysis.ReadSnapshot(ctx, tx, analysis.Selection{Statuses: allStatuses})
		if err != nil {
			return err
		}
		for _, b := range s.Balances {
			if want, ours := map[string]int64{payer: 1_000, payee: 0}[b.BankID]; ours && b.AvailableMinor != want {
				t.Errorf("bank %s: balance %d, want %d (before the settlement)", b.BankID, b.AvailableMinor, want)
			}
		}
		for _, x := range s.Payments {
			if x.ID == p && x.Status != "QUEUED" {
				t.Errorf("payment is %s, want QUEUED (before the settlement)", x.Status)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

type ledgerAt struct{ total, outsideSettlement int64 }

// checkWholeSnapshot reads a snapshot of the whole network and, in the same
// transaction, the ledger. It returns the first disagreement and how many of
// ids were SETTLED at that instant.
func checkWholeSnapshot(ctx context.Context, pool *pgxpool.Pool, ids map[string]bool) (settled int, err error) {
	err = analysis.InSnapshotTx(ctx, pool, func(tx pgx.Tx) error {
		s, err := analysis.ReadSnapshot(ctx, tx, analysis.Selection{Statuses: allStatuses})
		if err != nil {
			return err
		}
		ledger := map[string]ledgerAt{}
		rows, err := tx.Query(ctx, `SELECT a.bank_id::text, COALESCE(sum(e.credit_minor - e.debit_minor), 0)::bigint,
				COALESCE(sum(e.credit_minor - e.debit_minor) FILTER (WHERE t.transaction_type <> 'SETTLEMENT'), 0)::bigint
			FROM accounts a LEFT JOIN ledger_entries e ON e.account_id = a.id
			LEFT JOIN ledger_transactions t ON t.id = e.ledger_transaction_id
			WHERE a.kind = 'PARTICIPANT' GROUP BY a.bank_id`)
		if err != nil {
			return err
		}
		var id string
		var l ledgerAt
		var ledgerSum int64
		if _, err := pgx.ForEachRow(rows, []any{&id, &l.total, &l.outsideSettlement}, func() error {
			ledger[id] = l
			ledgerSum += l.total
			return nil
		}); err != nil {
			return err
		}
		var funding int64
		if err := tx.QueryRow(ctx, `SELECT available_balance FROM accounts WHERE kind = 'FUNDING_SOURCE' AND currency = 'INR'`).Scan(&funding); err != nil {
			return err
		}

		// 1. All participant balances together = the ledger = what the funding source put in.
		var sum int64
		for _, b := range s.Balances {
			sum += b.AvailableMinor
		}
		if len(s.Balances) != len(ledger) || sum != ledgerSum || sum != -funding {
			return fmt.Errorf("sum of %d balances %d, ledger total %d (%d accounts), funding source %d", len(s.Balances), sum, ledgerSum, len(ledger), funding)
		}
		// 2. Every bank: balance = its ledger entries, and = money from outside
		//    settlement + received - sent by the payments the snapshot itself shows as SETTLED.
		//    Settlements only move money between participants, so check 1 alone cannot see a torn read.
		flow := map[string]int64{}
		for _, p := range s.Payments {
			if p.Status == "SETTLED" {
				flow[p.PayerBankID] -= p.AmountMinor
				flow[p.PayeeBankID] += p.AmountMinor
				if ids[p.ID] {
					settled++
				}
			}
		}
		for _, b := range s.Balances {
			l := ledger[b.BankID]
			if b.AvailableMinor != l.total {
				return fmt.Errorf("bank %s: balance %d, ledger %d", b.BankID, b.AvailableMinor, l.total)
			}
			if want := l.outsideSettlement + flow[b.BankID]; b.AvailableMinor != want {
				return fmt.Errorf("bank %s: balance %d, but its SETTLED payments give %d", b.BankID, b.AvailableMinor, want)
			}
		}
		return nil
	})
	return settled, err
}

func TestSnapshotIsConsistentWhileBatchesSettle(t *testing.T) {
	c := newAPI(t)
	ctx := context.Background()
	const banks, perBatch = 6, 40
	var bankIDs, accounts []string
	for range banks {
		b, a := simBank(t, c.pool, 100_000)
		bankIDs, accounts = append(bankIDs, b), append(accounts, a)
	}
	ids := map[string]bool{}
	var batches []string
	for n := range 2 { // two batches run at once (the run limit)
		var members []string
		for i := range perBatch {
			p := queuedPayment(t, c.pool, bankIDs[(i+n)%banks], bankIDs[(i+n+1+i%3)%banks], int64(100+i))
			ids[p], members = true, append(members, p)
		}
		batches = append(batches, c.calculatedBatchOf(members...))
	}
	if _, err := checkWholeSnapshot(ctx, c.pool, ids); err != nil {
		t.Fatalf("before the runs: %v", err)
	}

	for _, b := range batches {
		c.mustStatus(c.do("POST", "/api/v1/settlement/batches/"+b+"/run", nil, nil), 202)
	}
	// Top-ups at the same time, so the total over all banks moves too.
	stop, topUps := make(chan struct{}), make(chan error, 1)
	go func() {
		for i := 0; ; i++ {
			select {
			case <-stop:
				topUps <- nil
				return
			default:
				if _, err := adjust(c.pool, accounts[i%banks], "TOP_UP", 7); err != nil {
					topUps <- err
					return
				}
			}
		}
	}()
	instants, snapshots := map[int]bool{}, 0
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); {
		n, err := checkWholeSnapshot(ctx, c.pool, ids)
		if err != nil {
			t.Errorf("snapshot %d: %v", snapshots, err)
			break
		}
		snapshots++
		instants[n] = true
		if n == len(ids) {
			break
		}
	}
	close(stop)
	if err := <-topUps; err != nil {
		t.Errorf("top-up: %v", err)
	}
	for _, b := range batches {
		if st := c.waitForBatch(b); st != "COMPLETED" {
			t.Errorf("batch %s", st)
		}
	}
	t.Logf("%d whole-network snapshots, %d different settled counts between 0 and %d", snapshots, len(instants), len(ids))
	if !t.Failed() && len(instants) < 5 {
		t.Errorf("only %d instants seen: the snapshots did not overlap the runs", len(instants))
	}
	assertLedgerConsistent(t, c.pool)
}

// ---------- A13: a broken analysis service ----------

func TestAnalysisServiceFailures(t *testing.T) {
	pool := migratedPool(t)
	a, _ := simBank(t, pool, 1_000)
	b, _ := simBank(t, pool, 0)
	p := queuedPayment(t, pool, a, b, 500)
	const secret = "Traceback: secret_internal_detail"
	answer := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		}
	}
	type want struct {
		status int
		code   string
	}
	down, broken := want{503, "analysis_unavailable"}, want{502, "analysis_error"}
	for _, tc := range []struct {
		name    string
		handler http.HandlerFunc // nil: nothing listens
		want    want
		logged  string
	}{
		{"down", nil, down, "refused"},
		{"slow", func(_ http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			<-r.Context().Done()
		}, down, "deadline exceeded"},
		{"slow body", func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			_, _ = io.WriteString(w, `{"disclaimer":`)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		}, down, "read response"},
		{"500", answer(500, secret), down, secret},
		{"503", answer(503, secret), down, secret},
		{"422", answer(422, `{"error":{"code":"validation_failed","message":"`+secret+`"}}`), broken, secret},
		{"404", answer(404, secret), broken, secret},
		{"redirect", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "http://example.invalid/", http.StatusFound)
		}, broken, "status 302"},
		{"garbage", answer(200, "<html>"+secret), broken, "not a JSON object"},
		{"truncated JSON", answer(200, `{"disclaimer":"x","items":[`), broken, "not a JSON object"},
		{"JSON array", answer(200, `[]`), broken, "not a JSON object"},
		{"JSON null", answer(200, `null`), broken, "no disclaimer"},
		{"no disclaimer (A7)", answer(200, `{"affected_payments":[]}`), broken, "no disclaimer"},
		{"too large", answer(200, `{"disclaimer":"`+strings.Repeat("x", 5_000)+`"}`), broken, "larger than"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub := httptest.NewServer(tc.handler)
			if tc.handler == nil {
				stub.Close()
			} else {
				t.Cleanup(stub.Close)
			}
			c, logs := newAnalysisAPI(t, pool, stub.URL, func(cl *analysis.Client) {
				cl.Timeout = time.Second
				cl.MaxResponse = 4_000
			})
			paths := analysisPaths(p, a)
			for _, path := range []string{paths[0], paths[2], paths[4]} { // each endpoint once
				start := time.Now()
				r := c.do("GET", path, nil, nil)
				if el := time.Since(start); el > 5*time.Second {
					t.Errorf("took %v", el)
				}
				if r.Status != tc.want.status || r.errCode() != tc.want.code {
					t.Errorf("%d %s, want %d %s", r.Status, r.errCode(), tc.want.status, tc.want.code)
				}
				if got := r.Header.Get("Retry-After"); (got == "5") != (tc.want == down) {
					t.Errorf("Retry-After = %q", got)
				}
				if body := string(r.Raw); strings.Contains(body, "secret") || strings.Contains(body, "127.0.0.1") {
					t.Errorf("internal detail leaked: %s", body)
				}
				if tc.want == broken {
					ref, _ := details(r)["ref"].(string)
					if len(ref) != 12 || !strings.Contains(logs.String(), "ref="+ref) {
						t.Errorf("ref %q not in the log", ref)
					}
				}
			}
			if !strings.Contains(logs.String(), tc.logged) {
				t.Errorf("cause %q not logged: %s", tc.logged, logs.String())
			}
			// The rest of the API does not depend on the service.
			c.mustStatus(c.do("GET", "/api/v1/banks?limit=1", nil, nil), 200)
		})
	}
}

// A slow analysis must not hold a database connection: with a pool of one,
// other requests still work while the service is being waited for.
func TestAnalysisReleasesItsConnectionBeforeTheCall(t *testing.T) {
	migratedPool(t)
	cfg, err := pgxpool.ParseConfig(testDatabaseURL(t))
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 1
	one, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(one.Close)
	arrived, release := make(chan struct{}), make(chan struct{})
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		close(arrived)
		<-release
		_, _ = io.WriteString(w, stubAnswer)
	}))
	t.Cleanup(stub.Close)
	c, _ := newAnalysisAPI(t, one, stub.URL, nil)
	done := make(chan response, 1)
	go func() {
		r, _ := c.send("GET", "/api/v1/analysis/network", nil, nil)
		done <- r
	}()
	select {
	case <-arrived:
	case r := <-done:
		close(release)
		t.Fatalf("no call reached the service: %d %s", r.Status, r.Raw)
	}
	ok := timedRequest(&http.Client{Timeout: 5 * time.Second}, "GET", c.base+"/api/v1/banks?limit=1")
	close(release)
	if ok.err != nil || ok.status != 200 {
		t.Errorf("GET /banks during a slow analysis: %d %v", ok.status, ok.err)
	}
	if r := <-done; r.Status != 200 {
		t.Errorf("analysis: %d %s", r.Status, r.Raw)
	}
}
