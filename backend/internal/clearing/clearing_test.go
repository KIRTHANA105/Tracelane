package clearing

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"reflect"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

// pay builds a payment between simulated banks whose id is "bank-<code>".
func pay(id, from, to string, amount int64) Payment {
	return Payment{ID: id, PayerBankID: "bank-" + from, PayeeBankID: "bank-" + to, PayerCode: from, PayeeCode: to,
		AmountMinor: amount, Priority: 3, CreatedAt: t0}
}

func mustCalc(t *testing.T, ps []Payment, avail map[string]int64) Result {
	t.Helper()
	r, err := Calculate(ps, avail)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// Spec example: A->B 100, B->A 70. Gross 170, net 30.
func TestSpecExample(t *testing.T) {
	r := mustCalc(t, []Payment{pay("p1", "A", "B", 100), pay("p2", "B", "A", 70)}, nil)
	if r.GrossMinor != 170 || r.BilateralNetMinor != 30 || r.MultilateralNetMinor != 30 || r.SavingsMinor != 140 || r.SavingsPercent != "82.35" {
		t.Fatalf("got gross %d bilateral %d net %d savings %d (%s%%)", r.GrossMinor, r.BilateralNetMinor, r.MultilateralNetMinor, r.SavingsMinor, r.SavingsPercent)
	}
	if len(r.Pairs) != 1 || r.Pairs[0].NetPayer != "A" || r.Pairs[0].NetPayee != "B" || r.Pairs[0].NetMinor != 30 {
		t.Fatalf("pair %+v", r.Pairs)
	}
	t.Logf("spec example: gross %d, bilateral %d, multilateral net %d, savings %d (%s%%)",
		r.GrossMinor, r.BilateralNetMinor, r.MultilateralNetMinor, r.SavingsMinor, r.SavingsPercent)
}

// Worked example from docs/phase3-plan.md §5: A->B 100, B->A 70, B->C 50, C->A 40.
func TestWorkedExample(t *testing.T) {
	avail := map[string]int64{"bank-A": 0, "bank-B": 5, "bank-C": 0}
	r := mustCalc(t, []Payment{pay("p1", "A", "B", 100), pay("p2", "B", "A", 70), pay("p3", "B", "C", 50), pay("p4", "C", "A", 40)}, avail)

	want := Result{
		PaymentCount: 4, GrossMinor: 260, BilateralNetMinor: 120, MultilateralNetMinor: 20,
		SavingsMinor: 240, SavingsPercent: "92.30",
		Banks: []BankPosition{
			{BankID: "bank-A", BankCode: "A", GrossOutMinor: 100, GrossInMinor: 110, NetPositionMinor: 10, AvailableMinor: 0},
			{BankID: "bank-B", BankCode: "B", GrossOutMinor: 120, GrossInMinor: 100, NetPositionMinor: -20, AvailableMinor: 5, ShortfallMinor: 15},
			{BankID: "bank-C", BankCode: "C", GrossOutMinor: 40, GrossInMinor: 50, NetPositionMinor: 10, AvailableMinor: 0},
		},
		Pairs: []PairPosition{
			{BankACode: "A", BankBCode: "B", AToBMinor: 100, BToAMinor: 70, NetMinor: 30, NetPayer: "A", NetPayee: "B", GrossMinor: 170, Payments: 2},
			{BankACode: "A", BankBCode: "C", AToBMinor: 0, BToAMinor: 40, NetMinor: 40, NetPayer: "C", NetPayee: "A", GrossMinor: 40, Payments: 1},
			{BankACode: "B", BankBCode: "C", AToBMinor: 50, BToAMinor: 0, NetMinor: 50, NetPayer: "B", NetPayee: "C", GrossMinor: 50, Payments: 1},
		},
	}
	if !reflect.DeepEqual(r, want) {
		got, _ := json.MarshalIndent(r, "", " ")
		t.Fatalf("worked example mismatch:\n%s", got)
	}
	out, _ := json.Marshal(r)
	t.Logf("worked example JSON: %s", out)
}

func TestNoPayments(t *testing.T) {
	r := mustCalc(t, nil, nil)
	out, _ := json.Marshal(r)
	want := `{"payment_count":0,"gross_total_minor":0,"bilateral_net_total_minor":0,"multilateral_net_total_minor":0,"savings_minor":0,"savings_percent":"0.00","banks":[],"pairs":[]}`
	if string(out) != want {
		t.Fatalf("got %s", out)
	}
}

func TestPercentTruncatesWithoutFloats(t *testing.T) {
	cases := []struct {
		part, whole int64
		want        string
	}{
		{1, 3, "33.33"}, {2, 3, "66.66"}, {0, 5, "0.00"}, {5, 5, "100.00"}, {240, 260, "92.30"},
		{9_000_000_000_000_000_000 - 1, 9_000_000_000_000_000_000, "99.99"}, // part*10000 overflows int64
	}
	for _, c := range cases {
		if got := percent(c.part, c.whole); got != c.want {
			t.Errorf("percent(%d, %d) = %s, want %s", c.part, c.whole, got, c.want)
		}
	}
}

func TestInvalidInput(t *testing.T) {
	cases := map[string][]Payment{
		"zero amount":       {pay("p1", "A", "B", 0)},
		"amount above cap":  {pay("p1", "A", "B", MaxAmountMinor+1)},
		"same bank":         {pay("p1", "A", "A", 10)},
		"duplicate id":      {pay("p1", "A", "B", 10), pay("p1", "B", "A", 10)},
		"code on two banks": {pay("p1", "A", "B", 10), {ID: "p2", PayerBankID: "other", PayeeBankID: "bank-B", PayerCode: "A", PayeeCode: "B", AmountMinor: 1}},
	}
	for name, ps := range cases {
		if _, err := Calculate(ps, nil); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
}

func TestOverflowIsAnError(t *testing.T) {
	// 9,224 payments at the 10^15 cap exceed int64 (≈ 9.22 × 10^18).
	ps := make([]Payment, 9_224)
	for i := range ps {
		ps[i] = pay(fmt.Sprintf("p%d", i), "A", "B", MaxAmountMinor)
	}
	if _, err := Calculate(ps, nil); !errors.Is(err, ErrOverflow) {
		t.Fatalf("want ErrOverflow, got %v", err)
	}
	if _, err := Calculate(ps[:9_000], nil); err != nil {
		t.Fatalf("9,000 payments at the cap must still fit: %v", err)
	}
}

// randomSet generates a seeded random payment set with 2-8 banks and 0-80
// payments. Amounts are mostly small, sometimes at the 10^15 cap.
func randomSet(seed uint64) ([]Payment, map[string]int64) {
	rng := rand.New(rand.NewPCG(seed, 0x5eed))
	nBanks := 2 + rng.IntN(7)
	codes := make([]string, nBanks)
	avail := map[string]int64{}
	for i := range codes {
		codes[i] = fmt.Sprintf("SIM%02d", i)
		avail["bank-"+codes[i]] = rng.Int64N(2_000_000)
	}
	n := rng.IntN(81)
	ps := make([]Payment, n)
	for i := range ps {
		from := rng.IntN(nBanks)
		to := (from + 1 + rng.IntN(nBanks-1)) % nBanks
		amount := 1 + rng.Int64N(1_000_000)
		if rng.IntN(20) == 0 {
			amount = MaxAmountMinor
		}
		ps[i] = pay(fmt.Sprintf("p%04d", i), codes[from], codes[to], amount)
		ps[i].CreatedAt = t0.Add(time.Duration(rng.IntN(1000)) * time.Second)
	}
	return ps, avail
}

// TestPropertyRandomSets checks 1,000 seeded random payment sets against an
// independent brute-force reference written here, plus determinism.
func TestPropertyRandomSets(t *testing.T) {
	const sets = 1000
	var totalPayments, nonTrivial int
	for seed := range uint64(sets) {
		ps, avail := randomSet(seed)
		r, err := Calculate(ps, avail)
		if err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
		totalPayments += len(ps)

		// Reference: brute force with plain loops.
		var gross int64
		out, in := map[string]int64{}, map[string]int64{}
		flow := map[[2]string]int64{}
		for _, p := range ps {
			gross += p.AmountMinor
			out[p.PayerCode] += p.AmountMinor
			in[p.PayeeCode] += p.AmountMinor
			flow[[2]string{p.PayerCode, p.PayeeCode}] += p.AmountMinor
		}
		var bilateral, multilateral, sumNet int64
		var codes []string
		for c := range out {
			codes = append(codes, c)
		}
		for c := range in {
			if _, ok := out[c]; !ok {
				codes = append(codes, c)
			}
		}
		for i := range codes {
			for j := i + 1; j < len(codes); j++ {
				d := flow[[2]string{codes[i], codes[j]}] - flow[[2]string{codes[j], codes[i]}]
				bilateral += max(d, -d)
			}
			net := in[codes[i]] - out[codes[i]]
			sumNet += net
			if net < 0 {
				multilateral -= net
			}
		}

		// Properties.
		if sumNet != 0 {
			t.Fatalf("seed %d: reference net positions sum to %d", seed, sumNet)
		}
		var resultNet int64
		for _, b := range r.Banks {
			resultNet += b.NetPositionMinor
			if b.NetPositionMinor != b.GrossInMinor-b.GrossOutMinor || b.GrossOutMinor != out[b.BankCode] || b.GrossInMinor != in[b.BankCode] {
				t.Fatalf("seed %d: bank %s figures %+v do not match reference", seed, b.BankCode, b)
			}
			wantShort := max(0, -b.NetPositionMinor-avail[b.BankID])
			if b.ShortfallMinor != wantShort {
				t.Fatalf("seed %d: bank %s shortfall %d, want %d", seed, b.BankCode, b.ShortfallMinor, wantShort)
			}
		}
		if resultNet != 0 {
			t.Fatalf("seed %d: net positions sum to %d, want 0", seed, resultNet)
		}
		if r.GrossMinor != gross || r.BilateralNetMinor != bilateral || r.MultilateralNetMinor != multilateral {
			t.Fatalf("seed %d: gross/bilateral/net %d/%d/%d, reference %d/%d/%d", seed,
				r.GrossMinor, r.BilateralNetMinor, r.MultilateralNetMinor, gross, bilateral, multilateral)
		}
		if !(r.MultilateralNetMinor <= r.BilateralNetMinor && r.BilateralNetMinor <= r.GrossMinor) {
			t.Fatalf("seed %d: ordering broken: multilateral %d, bilateral %d, gross %d", seed,
				r.MultilateralNetMinor, r.BilateralNetMinor, r.GrossMinor)
		}
		if r.MultilateralNetMinor < r.BilateralNetMinor {
			nonTrivial++
		}

		// Determinism: same input -> byte-identical JSON, also with the input
		// order reversed and shuffled (map iteration order must not leak out).
		first, _ := json.Marshal(r)
		variants := [][]Payment{ps, reversed(ps), shuffled(ps, seed)}
		for vi, v := range variants {
			again, err := Calculate(v, avail)
			if err != nil {
				t.Fatal(err)
			}
			b, _ := json.Marshal(again)
			if !bytes.Equal(first, b) {
				t.Fatalf("seed %d variant %d: output differs:\n%s\n%s", seed, vi, first, b)
			}
		}
	}
	t.Logf("%d seeded sets, %d payments: all properties held; multilateral < bilateral in %d sets", sets, totalPayments, nonTrivial)
}

func reversed(ps []Payment) []Payment {
	out := make([]Payment, len(ps))
	for i, p := range ps {
		out[len(ps)-1-i] = p
	}
	return out
}

func shuffled(ps []Payment, seed uint64) []Payment {
	out := append([]Payment(nil), ps...)
	rand.New(rand.NewPCG(seed, 99)).Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
	return out
}
