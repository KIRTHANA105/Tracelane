package scenario

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/clearset/backend/internal/api"
)

// Disruption types (the simulator's names, analysis-service/app/schemas.py).
const (
	TypePaymentDelay    = "PAYMENT_DELAY"
	TypeLiquidityShock  = "LIQUIDITY_SHOCK"
	TypeBankOutage      = "BANK_OUTAGE"
	TypePaymentFailure  = "PAYMENT_FAILURE"
	TypeIncreasedVolume = "INCREASED_VOLUME"
)

var Types = []string{TypePaymentDelay, TypeLiquidityShock, TypeBankOutage, TypePaymentFailure, TypeIncreasedVolume}

const (
	MaxDisruptions = 20
	maxSlots       = 50
	maxVolume      = 1_000
	maxAmountMinor = 1_000_000_000_000_000 // the simulator's and the payment API's bound
)

// Disruption is one disruption as stored and as sent to the simulator. Only the fields of its type are set;
// every number that is set is at least 1, so omitempty cannot hide a real value.
type Disruption struct {
	Type           string `json:"type"`
	PaymentID      string `json:"payment_id,omitempty"`
	BankID         string `json:"bank_id,omitempty"`
	DelaySlots     int64  `json:"delay_slots,omitempty"`
	DurationSlots  int64  `json:"duration_slots,omitempty"`
	AmountMinor    int64  `json:"amount_minor,omitempty"`
	Count          int64  `json:"count,omitempty"`
	MinAmountMinor int64  `json:"min_amount_minor,omitempty"`
	MaxAmountMinor int64  `json:"max_amount_minor,omitempty"`
	SpreadSlots    int64  `json:"spread_slots,omitempty"`
}

// disruptionRequest is the wire format. Pointers tell "missing" from a value.
type disruptionRequest struct {
	Type           string  `json:"type"`
	PaymentID      *string `json:"payment_id"`
	BankID         *string `json:"bank_id"`
	DelaySlots     *int64  `json:"delay_slots"`
	DurationSlots  *int64  `json:"duration_slots"`
	AmountMinor    *int64  `json:"amount_minor"`
	Count          *int64  `json:"count"`
	MinAmountMinor *int64  `json:"min_amount_minor"`
	MaxAmountMinor *int64  `json:"max_amount_minor"`
	SpreadSlots    *int64  `json:"spread_slots"`
}

// normalize checks the shape of a disruption: its type, exactly the fields that type takes, and their ranges.
// What depends on the snapshot (does the payment exist, is the shock larger than the balance, ...) is checked
// by the simulator's /v1/validate.
func normalize(req disruptionRequest) (Disruption, error) {
	var v api.Validator
	d := Disruption{Type: strings.ToUpper(strings.TrimSpace(req.Type))}

	type field struct {
		name string
		set  bool
	}
	fields := []field{
		{"payment_id", req.PaymentID != nil}, {"bank_id", req.BankID != nil}, {"delay_slots", req.DelaySlots != nil},
		{"duration_slots", req.DurationSlots != nil}, {"amount_minor", req.AmountMinor != nil}, {"count", req.Count != nil},
		{"min_amount_minor", req.MinAmountMinor != nil}, {"max_amount_minor", req.MaxAmountMinor != nil},
		{"spread_slots", req.SpreadSlots != nil},
	}
	var need []string
	switch d.Type {
	case TypePaymentDelay:
		need = []string{"payment_id", "delay_slots"}
	case TypeLiquidityShock:
		need = []string{"bank_id", "amount_minor"}
	case TypeBankOutage:
		need = []string{"bank_id", "duration_slots"}
	case TypePaymentFailure:
		need = []string{"payment_id"}
	case TypeIncreasedVolume:
		need = []string{"count", "min_amount_minor", "max_amount_minor", "spread_slots"}
	default:
		v.Add("type", "must be one of "+strings.Join(Types, ", "))
		return d, v.Err()
	}
	for _, f := range fields {
		wanted := false
		for _, n := range need {
			wanted = wanted || n == f.name
		}
		switch {
		case wanted && !f.set:
			v.Add(f.name, "is required for "+d.Type)
		case !wanted && f.set:
			v.Add(f.name, "is not used by "+d.Type)
		}
	}
	if err := v.Err(); err != nil {
		return d, err
	}

	id := func(name string, p *string) string {
		s := strings.ToLower(strings.TrimSpace(*p))
		v.Check(api.IsUUID(s), name, "must be a UUID")
		return s
	}
	num := func(name string, p *int64, max int64) int64 {
		v.Check(*p >= 1 && *p <= max, name, fmt.Sprintf("must be 1 to %d", max))
		return *p
	}
	if req.PaymentID != nil {
		d.PaymentID = id("payment_id", req.PaymentID)
	}
	if req.BankID != nil {
		d.BankID = id("bank_id", req.BankID)
	}
	if req.DelaySlots != nil {
		d.DelaySlots = num("delay_slots", req.DelaySlots, maxSlots)
	}
	if req.DurationSlots != nil {
		d.DurationSlots = num("duration_slots", req.DurationSlots, maxSlots)
	}
	if req.AmountMinor != nil {
		d.AmountMinor = num("amount_minor", req.AmountMinor, maxAmountMinor)
	}
	if req.Count != nil {
		d.Count = num("count", req.Count, maxVolume)
	}
	if req.MinAmountMinor != nil {
		d.MinAmountMinor = num("min_amount_minor", req.MinAmountMinor, maxAmountMinor)
	}
	if req.MaxAmountMinor != nil {
		d.MaxAmountMinor = num("max_amount_minor", req.MaxAmountMinor, maxAmountMinor)
	}
	if req.SpreadSlots != nil {
		d.SpreadSlots = num("spread_slots", req.SpreadSlots, maxSlots)
	}
	if v.Valid() && d.Type == TypeIncreasedVolume && d.MinAmountMinor > d.MaxAmountMinor {
		v.Add("min_amount_minor", "must not exceed max_amount_minor")
	}
	return d, v.Err()
}

func tooManyDisruptions() error {
	return api.NewError(http.StatusUnprocessableEntity, "too_many_disruptions",
		fmt.Sprintf("a scenario takes at most %d disruptions", MaxDisruptions)).
		WithDetails(map[string]any{"max_disruptions": MaxDisruptions})
}
