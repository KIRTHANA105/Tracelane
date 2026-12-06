package payment

import (
	"errors"
	"slices"
	"testing"

	"github.com/clearset/backend/internal/api"
)

const (
	bankA = "0b9d6a0e-2c1f-4c8e-9a51-3f3c1d2e4b5a"
	bankB = "1c8e7b1f-3d2a-4b9f-8a62-4e4d2f3a5c6b"
)

func ptr[T any](v T) *T { return &v }

func valid() createRequest {
	return createRequest{ExternalRef: "SIM-1", PayerBankID: bankA, PayeeBankID: bankB,
		AmountMinor: ptr[int64](100), Currency: "INR"}
}

func fields(t *testing.T, err error) []string {
	t.Helper()
	var e *api.Error
	if !errors.As(err, &e) {
		t.Fatalf("expected validation error, got %v", err)
	}
	var out []string
	for _, f := range e.Fields {
		out = append(out, f.Field)
	}
	return out
}

func TestNormalizeAmountRules(t *testing.T) {
	for _, tc := range []struct {
		name   string
		amount *int64
		ok     bool
	}{
		{"one paisa", ptr[int64](1), true},
		{"at cap", ptr[int64](MaxAmountMinor), true},
		{"missing/null", nil, false},
		{"zero", ptr[int64](0), false},
		{"negative", ptr[int64](-5), false},
		{"cap+1", ptr[int64](MaxAmountMinor + 1), false},
	} {
		req := valid()
		req.AmountMinor = tc.amount
		np, err := normalize(req)
		if tc.ok && (err != nil || np.AmountMinor != *tc.amount) {
			t.Errorf("%s: err=%v amount=%d", tc.name, err, np.AmountMinor)
		}
		if !tc.ok && !slices.Equal(fields(t, err), []string{"amount_minor"}) {
			t.Errorf("%s: fields=%v", tc.name, fields(t, err))
		}
	}
}

func TestNormalizeOtherRules(t *testing.T) {
	cases := map[string]func(*createRequest){
		"external_ref": func(r *createRequest) { r.ExternalRef = "  " },
		"payee_bank_id": func(r *createRequest) {
			r.PayeeBankID = r.PayerBankID
		},
		"payer_bank_id": func(r *createRequest) { r.PayerBankID = "not-a-uuid" },
		"currency":      func(r *createRequest) { r.Currency = "USD" },
		"priority":      func(r *createRequest) { r.Priority = ptr[int64](6) },
		"deadline_at":   func(r *createRequest) { r.DeadlineAt = ptr("tomorrow") },
	}
	for field, mutate := range cases {
		req := valid()
		mutate(&req)
		_, err := normalize(req)
		if got := fields(t, err); !slices.Contains(got, field) {
			t.Errorf("%s: fields = %v", field, got)
		}
	}
	// control characters in external_ref
	req := valid()
	req.ExternalRef = "SIM\n1"
	if _, err := normalize(req); err == nil {
		t.Error("control character accepted in external_ref")
	}
}

func TestNormalizeCanonicalisesForFingerprint(t *testing.T) {
	a := valid()
	b := valid()
	b.ExternalRef = "  SIM-1 "
	b.Currency = "inr"
	b.PayerBankID = "0B9D6A0E-2C1F-4C8E-9A51-3F3C1D2E4B5A" // upper-case UUID
	b.Priority = ptr[int64](DefaultPriority)               // explicit default
	na, _ := normalize(a)
	nb, err := normalize(b)
	if err != nil {
		t.Fatal(err)
	}
	if fingerprint("POST", "/api/v1/payments", na) != fingerprint("POST", "/api/v1/payments", nb) {
		t.Fatal("formatting differences changed the fingerprint")
	}

	c := valid()
	c.AmountMinor = ptr[int64](101)
	nc, _ := normalize(c)
	if fingerprint("POST", "/api/v1/payments", na) == fingerprint("POST", "/api/v1/payments", nc) {
		t.Fatal("different amount produced the same fingerprint")
	}
	if fingerprint("POST", "/api/v1/payments", na) == fingerprint("POST", "/api/v1/other", na) {
		t.Fatal("same body on a different endpoint produced the same fingerprint")
	}
}

func TestDeadlineIsNormalisedToUTCMicroseconds(t *testing.T) {
	req := valid()
	req.DeadlineAt = ptr("2030-01-01T10:00:00.1234567+05:30")
	np, err := normalize(req)
	if err != nil {
		t.Fatal(err)
	}
	if got := np.DeadlineAt.Format("2006-01-02T15:04:05.000000Z07:00"); got != "2030-01-01T04:30:00.123456Z" {
		t.Fatalf("deadline = %s", got)
	}
}

func TestStateMachine(t *testing.T) {
	for _, s := range []string{StatusSettled, StatusRejected, StatusFailed} {
		if !IsTerminal(s) {
			t.Errorf("%s should be terminal", s)
		}
	}
	for _, s := range []string{StatusReceived, StatusValidated, StatusQueued, StatusHeld, StatusDelayed} {
		if IsTerminal(s) {
			t.Errorf("%s should not be terminal", s)
		}
	}
	if len(transitions) != len(AllStatuses) {
		t.Errorf("transition table covers %d statuses, want %d", len(transitions), len(AllStatuses))
	}
}

func TestNoActionCanSettle(t *testing.T) {
	// I10: operator actions never reach SETTLED, from any status.
	for _, action := range Actions {
		for _, from := range AllStatuses {
			if to, ok := ActionTarget(action, from); ok {
				if to == StatusSettled {
					t.Errorf("%s from %s reaches SETTLED", action, from)
				}
				if !CanTransition(from, to) {
					t.Errorf("%s from %s -> %s is not in the transition graph", action, from, to)
				}
			}
		}
	}
}

func TestActionTargets(t *testing.T) {
	cases := []struct {
		action, from, to string
		ok               bool
	}{
		{ActionHold, StatusQueued, StatusHeld, true},
		{ActionHold, StatusDelayed, StatusHeld, true},
		{ActionHold, StatusHeld, "", false},
		{ActionRelease, StatusHeld, StatusQueued, true},
		{ActionRelease, StatusQueued, "", false},
		{ActionCancel, StatusValidated, StatusRejected, true},
		{ActionCancel, StatusQueued, StatusRejected, true},
		{ActionCancel, StatusHeld, StatusRejected, true},
		{ActionCancel, StatusDelayed, "", false},
		{ActionCancel, StatusSettled, "", false},
		{"SETTLE", StatusQueued, "", false},
	}
	for _, c := range cases {
		to, ok := ActionTarget(c.action, c.from)
		if ok != c.ok || to != c.to {
			t.Errorf("%s from %s = (%q,%v), want (%q,%v)", c.action, c.from, to, ok, c.to, c.ok)
		}
	}
}
