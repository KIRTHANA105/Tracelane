// Package payment implements simulated payment creation, validation,
// idempotency, duplicate detection, status transitions and history.
package payment

import "slices"

const (
	StatusReceived  = "RECEIVED"
	StatusValidated = "VALIDATED"
	StatusQueued    = "QUEUED"
	StatusSettled   = "SETTLED"
	StatusRejected  = "REJECTED"
	StatusHeld      = "HELD"
	StatusFailed    = "FAILED"
	StatusDelayed   = "DELAYED"
)

// AllStatuses lists every payment status.
var AllStatuses = []string{
	StatusReceived, StatusValidated, StatusQueued, StatusSettled,
	StatusRejected, StatusHeld, StatusFailed, StatusDelayed,
}

// transitions is the single Go definition of the allowed graph. The SQL
// function payment_transition_allowed (migration 000008) holds the same graph,
// and a test compares the two for all 64 (from, to) pairs.
var transitions = map[string][]string{
	StatusReceived:  {StatusValidated, StatusRejected},
	StatusValidated: {StatusQueued, StatusRejected},
	StatusQueued:    {StatusSettled, StatusHeld, StatusDelayed, StatusFailed, StatusRejected},
	StatusHeld:      {StatusQueued, StatusFailed, StatusRejected},
	StatusDelayed:   {StatusQueued, StatusHeld, StatusSettled, StatusFailed},
	StatusSettled:   {},
	StatusRejected:  {},
	StatusFailed:    {},
}

// CanTransition reports whether from -> to is an allowed status change.
func CanTransition(from, to string) bool {
	return slices.Contains(transitions[from], to)
}

// IsTerminal reports whether no further status change is possible.
func IsTerminal(status string) bool {
	next, ok := transitions[status]
	return ok && len(next) == 0
}

// Operator actions (POST /payments/{id}/actions). No action can reach SETTLED:
// only the settlement engine (Phase 3) may settle, with ledger entries.
const (
	ActionHold    = "HOLD"
	ActionRelease = "RELEASE"
	ActionCancel  = "CANCEL"
)

var Actions = []string{ActionHold, ActionRelease, ActionCancel}

type actionRule struct {
	from []string
	to   string
}

var actionRules = map[string]actionRule{
	ActionHold:    {from: []string{StatusQueued, StatusDelayed}, to: StatusHeld},
	ActionRelease: {from: []string{StatusHeld}, to: StatusQueued},
	ActionCancel:  {from: []string{StatusValidated, StatusQueued, StatusHeld}, to: StatusRejected},
}

// ActionTarget returns the status an action moves a payment to from the given
// status, or ok=false if the action is not available in that status.
func ActionTarget(action, from string) (to string, ok bool) {
	rule, found := actionRules[action]
	if !found || !slices.Contains(rule.from, from) {
		return "", false
	}
	return rule.to, true
}
