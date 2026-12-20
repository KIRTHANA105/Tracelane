// Package planner proposes the order in which a batch's payments are attempted
// (docs/phase3-summary.md).
//
// A Planner is pure: it reads only the Snapshot it is given (no database, no
// clock, no randomness) and returns the same Schedule for the same snapshot,
// whatever order the snapshot lists its payments in. The schedule is advice
// only: the settlement executor re-checks every payment, bank and balance
// under lock, so a planner can choose a poor order but cannot break a
// financial invariant. FEASIBLE_FIRST and CP_SAT plug in here in Phase 7.
package planner

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/clearset/backend/internal/clearing"
)

// Strategy names (settlement_batches.strategy).
const (
	FIFO          = "FIFO"
	Priority      = "PRIORITY"
	FeasibleFirst = "FEASIBLE_FIRST"
	CPSAT         = "CP_SAT"
)

// Strategies lists every strategy the database accepts.
var Strategies = []string{FIFO, Priority, FeasibleFirst, CPSAT}

// Snapshot is everything a planner may look at. Balances and BankStatus are
// unused by FIFO and PRIORITY; FEASIBLE_FIRST and CP_SAT (Phase 7) need them.
type Snapshot struct {
	Payments   []clearing.Payment
	Balances   map[string]int64  // bank id -> available balance
	BankStatus map[string]string // bank id -> ACTIVE | PAUSED | OFFLINE
}

// Schedule is the proposed attempt order: every snapshot payment exactly once.
type Schedule struct {
	Strategy   string   `json:"strategy"`
	PaymentIDs []string `json:"payment_ids"`
}

// Planner proposes a schedule for a snapshot.
type Planner interface {
	Strategy() string
	Plan(Snapshot) (Schedule, error)
}

// ErrNotAvailable is returned for strategies that are not built yet (Phase 7).
var ErrNotAvailable = errors.New("strategy not available yet")

// ErrUnknownStrategy is returned for names that are not strategies at all.
var ErrUnknownStrategy = errors.New("unknown strategy")

// For returns the planner for a strategy name.
func For(strategy string) (Planner, error) {
	switch strategy {
	case FIFO:
		return fifo{}, nil
	case Priority:
		return priority{}, nil
	case FeasibleFirst, CPSAT:
		return nil, fmt.Errorf("%s: %w (planned for Phase 7)", strategy, ErrNotAvailable)
	default:
		return nil, fmt.Errorf("%q: %w; valid: %s", strategy, ErrUnknownStrategy, strings.Join(Strategies, ", "))
	}
}

// fifo orders by arrival: created_at, then id.
type fifo struct{}

func (fifo) Strategy() string { return FIFO }
func (fifo) Plan(s Snapshot) (Schedule, error) {
	return order(FIFO, s, func(a, b clearing.Payment) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), strings.Compare(a.ID, b.ID))
	})
}

// priority orders by priority (5 = most urgent first), then deadline (earliest
// first; payments without a deadline after those with one), then created_at, then id.
type priority struct{}

func (priority) Strategy() string { return Priority }
func (priority) Plan(s Snapshot) (Schedule, error) {
	return order(Priority, s, func(a, b clearing.Payment) int {
		return cmp.Or(
			cmp.Compare(b.Priority, a.Priority), // descending
			compareDeadline(a, b),
			a.CreatedAt.Compare(b.CreatedAt),
			strings.Compare(a.ID, b.ID),
		)
	})
}

func compareDeadline(a, b clearing.Payment) int {
	switch {
	case a.DeadlineAt == nil && b.DeadlineAt == nil:
		return 0
	case a.DeadlineAt == nil:
		return 1 // no deadline sorts last
	case b.DeadlineAt == nil:
		return -1
	default:
		return a.DeadlineAt.Compare(*b.DeadlineAt)
	}
}

// order sorts a copy of the payments (the snapshot is not modified). Every
// comparator ends with the unique id, so it is a total order and the result
// does not depend on the input order.
func order(strategy string, s Snapshot, compare func(a, b clearing.Payment) int) (Schedule, error) {
	ps := slices.Clone(s.Payments)
	seen := make(map[string]bool, len(ps))
	for _, p := range ps {
		if p.ID == "" || seen[p.ID] {
			return Schedule{}, fmt.Errorf("snapshot payment id %q is empty or duplicated", p.ID)
		}
		seen[p.ID] = true
	}
	slices.SortFunc(ps, compare)
	ids := make([]string, len(ps))
	for i, p := range ps {
		ids[i] = p.ID
	}
	return Schedule{Strategy: strategy, PaymentIDs: ids}, nil
}
