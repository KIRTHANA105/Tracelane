// Package clearing computes gross, bilateral-net and multilateral-net
// positions for a set of simulated payments (docs/phase3-summary.md).
//
// Calculate is a pure function: no database, no clock, no randomness. All
// money is integer minor units, and every list in the result is sorted by
// bank code, so the same input always produces byte-identical JSON regardless
// of the order of the input payments. Netting here is calculated and shown
// only; settlement in Phase 3 is gross, per payment.
package clearing

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"math/big"
	"slices"
	"strings"
	"time"
)

// MaxAmountMinor is the payment amount cap (10^15 minor units).
const MaxAmountMinor = 1_000_000_000_000_000

// Payment is the part of a payment that clearing and planning need.
type Payment struct {
	ID          string     `json:"id"`
	PayerBankID string     `json:"payer_bank_id"`
	PayeeBankID string     `json:"payee_bank_id"`
	PayerCode   string     `json:"payer_bank_code"`
	PayeeCode   string     `json:"payee_bank_code"`
	AmountMinor int64      `json:"amount_minor"`
	Priority    int        `json:"priority"`
	DeadlineAt  *time.Time `json:"deadline_at"`
	CreatedAt   time.Time  `json:"created_at"`
}

// BankPosition is one bank's figures. Net = gross_in - gross_out: positive
// means the bank receives on a net basis, negative means it pays.
type BankPosition struct {
	BankID           string `json:"bank_id"`
	BankCode         string `json:"bank_code"`
	GrossOutMinor    int64  `json:"gross_out_minor"`
	GrossInMinor     int64  `json:"gross_in_minor"`
	NetPositionMinor int64  `json:"net_position_minor"`
	AvailableMinor   int64  `json:"available_balance_minor"`
	// ShortfallMinor = max(0, -net - available): liquidity missing even if the
	// batch were settled on a multilateral net basis.
	ShortfallMinor int64 `json:"shortfall_minor"`
}

// PairPosition is the bilateral view of two banks; BankA sorts before BankB.
type PairPosition struct {
	BankACode  string `json:"bank_a_code"`
	BankBCode  string `json:"bank_b_code"`
	AToBMinor  int64  `json:"a_to_b_minor"`
	BToAMinor  int64  `json:"b_to_a_minor"`
	NetMinor   int64  `json:"net_minor"`      // |AToB - BToA|
	NetPayer   string `json:"net_payer_code"` // bank code that pays the net amount; "" if 0
	NetPayee   string `json:"net_payee_code"` // "" if 0
	GrossMinor int64  `json:"gross_minor"`    // AToB + BToA
	Payments   int    `json:"payment_count"`  // in both directions
}

// Result is the full clearing calculation for a set of payments.
type Result struct {
	PaymentCount int   `json:"payment_count"`
	GrossMinor   int64 `json:"gross_total_minor"`
	// BilateralNetMinor is the sum over bank pairs of |A->B - B->A|.
	BilateralNetMinor int64 `json:"bilateral_net_total_minor"`
	// MultilateralNetMinor is the sum of the negative net positions: the
	// liquidity needed if each bank only paid its net amount.
	MultilateralNetMinor int64 `json:"multilateral_net_total_minor"`
	SavingsMinor         int64 `json:"savings_minor"` // gross - multilateral net
	// SavingsPercent is savings / gross, truncated to two decimals, computed in
	// integer arithmetic ("92.30"). "0.00" when there are no payments.
	SavingsPercent string         `json:"savings_percent"`
	Banks          []BankPosition `json:"banks"`
	Pairs          []PairPosition `json:"pairs"`
}

// ErrOverflow means a total does not fit in int64 minor units.
var ErrOverflow = errors.New("clearing total exceeds the int64 range")

// Calculate computes the clearing figures. available maps bank id to the
// bank's available balance (banks absent from the map count as 0).
func Calculate(payments []Payment, available map[string]int64) (Result, error) {
	type bankAcc struct {
		id, code string
		out, in  int64
	}
	type pairKey struct{ a, b string } // bank codes, a < b
	type pairAcc struct {
		aToB, bToA int64
		n          int
	}
	banks := map[string]*bankAcc{} // by code
	pairs := map[pairKey]*pairAcc{}
	seen := map[string]bool{}
	var gross int64

	bank := func(id, code string) (*bankAcc, error) {
		b := banks[code]
		if b == nil {
			b = &bankAcc{id: id, code: code}
			banks[code] = b
		} else if b.id != id {
			return nil, fmt.Errorf("bank code %s used by two bank ids", code)
		}
		return b, nil
	}

	for _, p := range payments {
		switch {
		case p.ID == "" || seen[p.ID]:
			return Result{}, fmt.Errorf("payment id %q is empty or duplicated", p.ID)
		case p.AmountMinor <= 0 || p.AmountMinor > MaxAmountMinor:
			return Result{}, fmt.Errorf("payment %s: amount %d outside 1..10^15", p.ID, p.AmountMinor)
		case p.PayerBankID == p.PayeeBankID || p.PayerCode == p.PayeeCode:
			return Result{}, fmt.Errorf("payment %s: payer and payee are the same bank", p.ID)
		case p.PayerCode == "" || p.PayeeCode == "":
			return Result{}, fmt.Errorf("payment %s: bank codes are required", p.ID)
		}
		seen[p.ID] = true
		payer, err := bank(p.PayerBankID, p.PayerCode)
		if err != nil {
			return Result{}, err
		}
		payee, err := bank(p.PayeeBankID, p.PayeeCode)
		if err != nil {
			return Result{}, err
		}
		if gross, err = add(gross, p.AmountMinor); err != nil {
			return Result{}, err
		}
		// Per-bank and per-pair sums are each bounded by gross, so they cannot overflow.
		payer.out += p.AmountMinor
		payee.in += p.AmountMinor

		k := pairKey{p.PayerCode, p.PayeeCode}
		forward := true
		if k.a > k.b {
			k = pairKey{k.b, k.a}
			forward = false
		}
		pa := pairs[k]
		if pa == nil {
			pa = &pairAcc{}
			pairs[k] = pa
		}
		pa.n++
		if forward {
			pa.aToB += p.AmountMinor
		} else {
			pa.bToA += p.AmountMinor
		}
	}

	res := Result{PaymentCount: len(payments), GrossMinor: gross, Banks: []BankPosition{}, Pairs: []PairPosition{}}

	for _, code := range slices.Sorted(maps.Keys(banks)) {
		b := banks[code]
		net := b.in - b.out
		avail := available[b.id]
		pos := BankPosition{BankID: b.id, BankCode: code, GrossOutMinor: b.out, GrossInMinor: b.in,
			NetPositionMinor: net, AvailableMinor: avail}
		if net < 0 {
			res.MultilateralNetMinor += -net
			// shortfall = max(0, -net - avail); avail may be large, so compare first.
			if -net > avail {
				pos.ShortfallMinor = -net - avail
			}
		}
		res.Banks = append(res.Banks, pos)
	}

	keys := slices.SortedFunc(maps.Keys(pairs), func(x, y pairKey) int {
		if c := strings.Compare(x.a, y.a); c != 0 {
			return c
		}
		return strings.Compare(x.b, y.b)
	})
	for _, k := range keys {
		pa := pairs[k]
		pp := PairPosition{BankACode: k.a, BankBCode: k.b, AToBMinor: pa.aToB, BToAMinor: pa.bToA,
			GrossMinor: pa.aToB + pa.bToA, Payments: pa.n}
		switch {
		case pa.aToB > pa.bToA:
			pp.NetMinor, pp.NetPayer, pp.NetPayee = pa.aToB-pa.bToA, k.a, k.b
		case pa.bToA > pa.aToB:
			pp.NetMinor, pp.NetPayer, pp.NetPayee = pa.bToA-pa.aToB, k.b, k.a
		}
		res.BilateralNetMinor += pp.NetMinor
		res.Pairs = append(res.Pairs, pp)
	}

	res.SavingsMinor = res.GrossMinor - res.MultilateralNetMinor
	res.SavingsPercent = percent(res.SavingsMinor, res.GrossMinor)
	return res, nil
}

// percent returns part/whole as a percentage truncated to two decimals,
// using exact integer arithmetic (part*10000 can exceed int64, hence big.Int).
func percent(part, whole int64) string {
	if whole == 0 {
		return "0.00"
	}
	bp := new(big.Int).Mul(big.NewInt(part), big.NewInt(10000))
	bp.Quo(bp, big.NewInt(whole)) // basis points, truncated
	v := bp.Int64()
	return fmt.Sprintf("%d.%02d", v/100, v%100)
}

func add(a, b int64) (int64, error) {
	if b > 0 && a > math.MaxInt64-b {
		return 0, ErrOverflow
	}
	return a + b, nil
}
