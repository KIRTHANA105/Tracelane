package planner

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/clearset/backend/internal/clearing"
)

var t0 = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

func p(id string, priority int, createdMin int, deadlineMin *int) clearing.Payment {
	x := clearing.Payment{ID: id, PayerBankID: "bank-A", PayeeBankID: "bank-B", PayerCode: "A", PayeeCode: "B",
		AmountMinor: 100, Priority: priority, CreatedAt: t0.Add(time.Duration(createdMin) * time.Minute)}
	if deadlineMin != nil {
		d := t0.Add(time.Duration(*deadlineMin) * time.Minute)
		x.DeadlineAt = &d
	}
	return x
}

func ptr(i int) *int { return &i }

func plan(t *testing.T, strategy string, ps []clearing.Payment) []string {
	t.Helper()
	pl, err := For(strategy)
	if err != nil {
		t.Fatal(err)
	}
	s, err := pl.Plan(Snapshot{Payments: ps})
	if err != nil {
		t.Fatal(err)
	}
	if s.Strategy != strategy {
		t.Fatalf("schedule strategy %s", s.Strategy)
	}
	return s.PaymentIDs
}

func TestFIFO(t *testing.T) {
	ps := []clearing.Payment{
		p("c", 5, 3, nil),
		p("a", 1, 1, nil),
		p("e", 3, 2, nil), // same created_at as "b": tie broken by id
		p("b", 3, 2, nil),
		p("d", 2, 0, ptr(1)),
	}
	got := plan(t, FIFO, ps)
	want := []string{"d", "a", "b", "e", "c"}
	if !slices.Equal(got, want) {
		t.Fatalf("FIFO = %v, want %v", got, want)
	}
	t.Logf("FIFO order: %v", got)
}

func TestPriority(t *testing.T) {
	ps := []clearing.Payment{
		p("low-old", 1, 0, nil),
		p("p5-nodeadline", 5, 1, nil),
		p("p5-deadline-late", 5, 2, ptr(90)),
		p("p5-deadline-early", 5, 3, ptr(30)),
		p("p3-b", 3, 4, nil),
		p("p3-a", 3, 4, nil),     // same priority, no deadline, same created_at: id decides
		p("p3-older", 3, 2, nil), // same priority, older first
		p("p3-deadline", 3, 9, ptr(500)),
	}
	got := plan(t, Priority, ps)
	want := []string{
		"p5-deadline-early", "p5-deadline-late", "p5-nodeadline", // priority 5: deadline first, none last
		"p3-deadline", "p3-older", "p3-a", "p3-b", // priority 3
		"low-old",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("PRIORITY = %v\nwant       %v", got, want)
	}
	t.Logf("PRIORITY order: %v", got)
}

func TestPlanDoesNotModifySnapshot(t *testing.T) {
	ps := []clearing.Payment{p("b", 1, 2, nil), p("a", 5, 1, nil)}
	before := slices.Clone(ps)
	plan(t, Priority, ps)
	plan(t, FIFO, ps)
	if !slices.EqualFunc(ps, before, func(x, y clearing.Payment) bool { return x.ID == y.ID }) {
		t.Fatal("planner reordered the caller's slice")
	}
}

func TestEmptyAndDuplicate(t *testing.T) {
	if got := plan(t, FIFO, nil); len(got) != 0 || got == nil {
		t.Fatalf("empty snapshot: %#v (want empty, non-nil)", got)
	}
	pl, _ := For(FIFO)
	if _, err := pl.Plan(Snapshot{Payments: []clearing.Payment{p("x", 1, 0, nil), p("x", 2, 1, nil)}}); err == nil {
		t.Fatal("duplicate payment id must be an error")
	}
}

func TestStrategyAvailability(t *testing.T) {
	for _, s := range []string{FeasibleFirst, CPSAT} {
		if _, err := For(s); !errors.Is(err, ErrNotAvailable) {
			t.Errorf("%s: want ErrNotAvailable, got %v", s, err)
		} else {
			t.Logf("%s -> %v", s, err)
		}
	}
	if _, err := For("RANDOM"); !errors.Is(err, ErrUnknownStrategy) {
		t.Errorf("RANDOM: want ErrUnknownStrategy, got %v", err)
	}
}

// TestPropertyDeterministicPermutation: 1,000 seeded random snapshots. Each
// schedule contains every payment exactly once, respects the strategy's order
// between every adjacent pair, and is identical for shuffled input.
func TestPropertyDeterministicPermutation(t *testing.T) {
	for seed := range uint64(1000) {
		rng := rand.New(rand.NewPCG(seed, 7))
		n := rng.IntN(60)
		ps := make([]clearing.Payment, n)
		for i := range ps {
			var dl *int
			if rng.IntN(2) == 0 {
				dl = ptr(rng.IntN(20)) // few distinct values: many ties
			}
			ps[i] = p(fmt.Sprintf("p%03d", i), 1+rng.IntN(5), rng.IntN(10), dl)
		}
		byID := map[string]clearing.Payment{}
		for _, x := range ps {
			byID[x.ID] = x
		}
		shuffledPs := slices.Clone(ps)
		rng.Shuffle(len(shuffledPs), func(i, j int) { shuffledPs[i], shuffledPs[j] = shuffledPs[j], shuffledPs[i] })

		for _, strategy := range []string{FIFO, Priority} {
			got := plan(t, strategy, ps)
			if again := plan(t, strategy, shuffledPs); !slices.Equal(got, again) {
				t.Fatalf("seed %d %s: shuffled input changed the schedule", seed, strategy)
			}
			if len(got) != n {
				t.Fatalf("seed %d %s: %d ids for %d payments", seed, strategy, len(got), n)
			}
			sorted := slices.Sorted(slices.Values(got))
			if len(slices.Compact(sorted)) != n {
				t.Fatalf("seed %d %s: schedule repeats a payment", seed, strategy)
			}
			for i := 1; i < len(got); i++ {
				a, b := byID[got[i-1]], byID[got[i]]
				if !inOrder(strategy, a, b) {
					t.Fatalf("seed %d %s: %+v scheduled before %+v", seed, strategy, a, b)
				}
			}
		}
	}
}

// inOrder is an independent statement of each strategy's rule.
func inOrder(strategy string, a, b clearing.Payment) bool {
	if strategy == Priority {
		if a.Priority != b.Priority {
			return a.Priority > b.Priority
		}
		switch {
		case a.DeadlineAt != nil && b.DeadlineAt == nil:
			return true
		case a.DeadlineAt == nil && b.DeadlineAt != nil:
			return false
		case a.DeadlineAt != nil && !a.DeadlineAt.Equal(*b.DeadlineAt):
			return a.DeadlineAt.Before(*b.DeadlineAt)
		}
	}
	if !a.CreatedAt.Equal(b.CreatedAt) {
		return a.CreatedAt.Before(b.CreatedAt)
	}
	return a.ID < b.ID
}
