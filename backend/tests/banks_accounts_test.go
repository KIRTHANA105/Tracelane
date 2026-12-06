package tests

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestBanks(t *testing.T) {
	c := newAPI(t)
	ctx := context.Background()

	t.Run("create normalises code, defaults ACTIVE, audits", func(t *testing.T) {
		code := uniqueBankCode()
		r := c.mustStatus(c.do("POST", "/api/v1/banks",
			map[string]any{"bank_code": "  " + strings.ToLower(code) + " ", "name": "  Simulated Bank A  "}, nil), 201)
		if r.str("bank_code") != code || r.str("name") != "Simulated Bank A" || r.str("status") != "ACTIVE" {
			t.Fatalf("unexpected bank: %s", r.Raw)
		}
		if r.Header.Get("Location") != "/api/v1/banks/"+r.str("id") {
			t.Errorf("Location = %q", r.Header.Get("Location"))
		}
		if len(r.Body["accounts"].([]any)) != 0 {
			t.Errorf("new bank should have no accounts")
		}
		var after []byte
		if err := c.pool.QueryRow(ctx, `SELECT after_json FROM audit_events WHERE entity_type='bank' AND entity_id=$1 AND action='BANK_CREATED'`,
			r.str("id")).Scan(&after); err != nil {
			t.Fatalf("no BANK_CREATED audit row: %v", err)
		}
		var snap map[string]any
		_ = json.Unmarshal(after, &snap)
		if snap["bank_code"] != code {
			t.Errorf("audit after_json = %s", after)
		}
	})

	t.Run("duplicate bank_code is 409 regardless of case", func(t *testing.T) {
		code := uniqueBankCode()
		c.mustStatus(c.do("POST", "/api/v1/banks", map[string]any{"bank_code": code, "name": "Sim"}, nil), 201)
		r := c.do("POST", "/api/v1/banks", map[string]any{"bank_code": strings.ToLower(code), "name": "Sim 2"}, nil)
		if r.Status != 409 || r.errCode() != "bank_code_taken" {
			t.Fatalf("got %d %s", r.Status, r.Raw)
		}
	})

	t.Run("validation lists every bad field", func(t *testing.T) {
		r := c.do("POST", "/api/v1/banks", map[string]any{"bank_code": "a b", "name": "   ", "status": "CLOSED"}, nil)
		if r.Status != 400 || r.errCode() != "validation_failed" {
			t.Fatalf("got %d %s", r.Status, r.Raw)
		}
		got := r.fieldErrors()
		slices.Sort(got)
		if !slices.Equal(got, []string{"bank_code", "name", "status"}) {
			t.Fatalf("fields = %v", got)
		}
	})

	t.Run("get: 404 unknown, 400 malformed id", func(t *testing.T) {
		if r := c.do("GET", "/api/v1/banks/00000000-0000-0000-0000-000000000000", nil, nil); r.Status != 404 || r.errCode() != "bank_not_found" {
			t.Fatalf("got %d %s", r.Status, r.Raw)
		}
		if r := c.do("GET", "/api/v1/banks/abc", nil, nil); r.Status != 400 {
			t.Fatalf("got %d %s", r.Status, r.Raw)
		}
	})

	t.Run("patch updates name and status with before/after audit", func(t *testing.T) {
		id := c.createBank("", false)
		r := c.mustStatus(c.do("PATCH", "/api/v1/banks/"+id, map[string]any{"name": "Renamed Sim Bank", "status": "paused"}, nil), 200)
		if r.str("name") != "Renamed Sim Bank" || r.str("status") != "PAUSED" {
			t.Fatalf("patched = %s", r.Raw)
		}
		created, _ := time.Parse(time.RFC3339Nano, r.str("created_at"))
		updated, _ := time.Parse(time.RFC3339Nano, r.str("updated_at"))
		if !updated.After(created) {
			t.Errorf("updated_at %v not after created_at %v", updated, created)
		}
		var before, after []byte
		if err := c.pool.QueryRow(ctx, `SELECT before_json, after_json FROM audit_events
			WHERE entity_type='bank' AND entity_id=$1 AND action='BANK_UPDATED'`, id).Scan(&before, &after); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(before), `"ACTIVE"`) || !strings.Contains(string(after), `"PAUSED"`) {
			t.Errorf("before=%s after=%s", before, after)
		}

		// Same values again: no change, no extra audit row.
		c.mustStatus(c.do("PATCH", "/api/v1/banks/"+id, map[string]any{"status": "PAUSED"}, nil), 200)
		if n := c.count(`SELECT count(*) FROM audit_events WHERE entity_id=$1 AND action='BANK_UPDATED'`, id); n != 1 {
			t.Errorf("no-op patch wrote audit rows: %d", n)
		}
	})

	t.Run("patch rejects bank_code, empty body, unknown bank", func(t *testing.T) {
		id := c.createBank("", false)
		r := c.do("PATCH", "/api/v1/banks/"+id, map[string]any{"bank_code": "NEWCODE1"}, nil)
		if r.Status != 400 || !slices.Contains(r.fieldErrors(), "bank_code") {
			t.Fatalf("bank_code patch: %d %s", r.Status, r.Raw)
		}
		if r := c.do("PATCH", "/api/v1/banks/"+id, map[string]any{}, nil); r.Status != 400 {
			t.Fatalf("empty patch: %d %s", r.Status, r.Raw)
		}
		if r := c.do("PATCH", "/api/v1/banks/00000000-0000-0000-0000-000000000000", map[string]any{"name": "x"}, nil); r.Status != 404 {
			t.Fatalf("unknown bank: %d %s", r.Status, r.Raw)
		}
	})

	t.Run("list filters by status and rejects bad params", func(t *testing.T) {
		offline := c.createBank("OFFLINE", false)
		r := c.mustStatus(c.do("GET", "/api/v1/banks?status=OFFLINE&limit=100", nil, nil), 200)
		found := false
		for _, b := range r.data() {
			if b["status"] != "OFFLINE" {
				t.Fatalf("status filter leaked %v", b["status"])
			}
			found = found || b["id"] == offline
		}
		if !found {
			t.Error("newly created OFFLINE bank not in first page")
		}
		for _, q := range []string{"status=CLOSED", "stauts=ACTIVE", "limit=0", "cursor=bad"} {
			if r := c.do("GET", "/api/v1/banks?"+q, nil, nil); r.Status != 400 {
				t.Errorf("?%s: got %d", q, r.Status)
			}
		}
	})

	t.Run("list pages are newest first with no repeats", func(t *testing.T) {
		for range 3 {
			c.createBank("", false)
		}
		seen := map[string]bool{}
		var prev time.Time
		path := "/api/v1/banks?limit=2"
		for page := 0; page < 3; page++ {
			r := c.mustStatus(c.do("GET", path, nil, nil), 200)
			for _, b := range r.data() {
				id := b["id"].(string)
				if seen[id] {
					t.Fatalf("bank %s repeated across pages", id)
				}
				seen[id] = true
				ts, err := time.Parse(time.RFC3339Nano, b["created_at"].(string))
				if err != nil {
					t.Fatal(err)
				}
				if !prev.IsZero() && ts.After(prev) {
					t.Fatalf("not newest first: %v after %v", ts, prev)
				}
				prev = ts
			}
			if r.nextCursor() == "" {
				break
			}
			path = "/api/v1/banks?limit=2&cursor=" + r.nextCursor()
		}
		if len(seen) < 3 {
			t.Fatalf("saw only %d banks", len(seen))
		}
	})
}

func TestAccounts(t *testing.T) {
	c := newAPI(t)

	t.Run("create opens at zero; one per currency; shows on bank", func(t *testing.T) {
		bankID := c.createBank("", false)
		r := c.mustStatus(c.do("POST", "/api/v1/accounts", map[string]any{"bank_id": bankID, "currency": "inr"}, nil), 201)
		if r.str("currency") != "INR" || r.Body["available_balance_minor"].(float64) != 0 || r.Body["reserved_balance_minor"].(float64) != 0 {
			t.Fatalf("account = %s", r.Raw)
		}
		accID := r.str("id")
		dup := c.do("POST", "/api/v1/accounts", map[string]any{"bank_id": bankID, "currency": "INR"}, nil)
		if dup.Status != 409 || dup.errCode() != "account_exists" {
			t.Fatalf("duplicate account: %d %s", dup.Status, dup.Raw)
		}
		got := c.mustStatus(c.do("GET", "/api/v1/accounts/"+accID, nil, nil), 200)
		if got.str("bank_id") != bankID {
			t.Errorf("get = %s", got.Raw)
		}
		detail := c.mustStatus(c.do("GET", "/api/v1/banks/"+bankID, nil, nil), 200)
		if accs := detail.Body["accounts"].([]any); len(accs) != 1 || accs[0].(map[string]any)["id"] != accID {
			t.Errorf("bank detail accounts = %v", accs)
		}
		list := c.mustStatus(c.do("GET", "/api/v1/accounts?bank_id="+bankID, nil, nil), 200)
		if d := list.data(); len(d) != 1 || d[0]["id"] != accID {
			t.Errorf("list by bank = %s", list.Raw)
		}
		if n := c.count(`SELECT count(*) FROM audit_events WHERE entity_type='account' AND entity_id=$1 AND action='ACCOUNT_CREATED'`, accID); n != 1 {
			t.Errorf("ACCOUNT_CREATED audit rows = %d", n)
		}
	})

	t.Run("I12: balances cannot be set or changed through the API", func(t *testing.T) {
		bankID := c.createBank("", false)
		r := c.do("POST", "/api/v1/accounts", map[string]any{"bank_id": bankID, "currency": "INR", "available_balance": 500}, nil)
		if r.Status != 400 || !slices.Contains(r.fieldErrors(), "available_balance") {
			t.Fatalf("balance on create: %d %s", r.Status, r.Raw)
		}
		acc := c.mustStatus(c.do("POST", "/api/v1/accounts", map[string]any{"bank_id": bankID, "currency": "INR"}, nil), 201)
		p := c.do("PATCH", "/api/v1/accounts/"+acc.str("id"), map[string]any{"available_balance_minor": 1}, nil)
		if p.Status != 405 || p.errCode() != "method_not_allowed" {
			t.Fatalf("PATCH account: %d %s", p.Status, p.Raw)
		}
	})

	t.Run("validation and references", func(t *testing.T) {
		bankID := c.createBank("", false)
		if r := c.do("POST", "/api/v1/accounts", map[string]any{"bank_id": bankID, "currency": "USD"}, nil); r.Status != 400 || !slices.Contains(r.fieldErrors(), "currency") {
			t.Errorf("USD: %d %s", r.Status, r.Raw)
		}
		if r := c.do("POST", "/api/v1/accounts", map[string]any{"bank_id": "nope", "currency": "INR"}, nil); r.Status != 400 {
			t.Errorf("bad uuid: %d %s", r.Status, r.Raw)
		}
		r := c.do("POST", "/api/v1/accounts", map[string]any{"bank_id": "00000000-0000-0000-0000-000000000000", "currency": "INR"}, nil)
		if r.Status != 422 || r.errCode() != "bank_not_found" {
			t.Errorf("unknown bank: %d %s", r.Status, r.Raw)
		}
		if r := c.do("GET", "/api/v1/accounts/00000000-0000-0000-0000-000000000000", nil, nil); r.Status != 404 || r.errCode() != "account_not_found" {
			t.Errorf("unknown account: %d %s", r.Status, r.Raw)
		}
		if r := c.do("GET", "/api/v1/accounts?currency=USD", nil, nil); r.Status != 400 {
			t.Errorf("currency filter USD: %d", r.Status)
		}
	})
}
