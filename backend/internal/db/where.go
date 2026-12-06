package db

import (
	"fmt"
	"strings"
)

// Where builds a parameterised WHERE clause. Values only ever travel as
// $n arguments, never inside the SQL text (no SQL injection by construction).
type Where struct {
	conds []string
	args  []any
}

// Arg registers a value and returns its placeholder ($1, $2, ...).
func (w *Where) Arg(v any) string {
	w.args = append(w.args, v)
	return fmt.Sprintf("$%d", len(w.args))
}

// Add appends a condition built with placeholders from Arg.
func (w *Where) Add(cond string) {
	w.conds = append(w.conds, cond)
}

// SQL returns " WHERE c1 AND c2 ..." or "" when there are no conditions.
func (w *Where) SQL() string {
	if len(w.conds) == 0 {
		return ""
	}
	return " WHERE " + strings.Join(w.conds, " AND ")
}

// Args returns the values in placeholder order.
func (w *Where) Args() []any { return w.args }
