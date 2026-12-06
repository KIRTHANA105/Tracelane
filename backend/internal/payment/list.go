package payment

import (
	"net/http"

	"github.com/clearset/backend/internal/api"
	"github.com/clearset/backend/internal/db"
)

// list serves GET /payments: filters, newest first, keyset pagination.
// created_from/created_to form the half-open range [created_from, created_to).
func (h *Handler) list(w http.ResponseWriter, r *http.Request) error {
	q := api.NewQuery(r)
	q.AllowOnly("status", "payer_bank_id", "payee_bank_id", "bank_id", "external_ref",
		"priority_min", "priority_max", "amount_min_minor", "amount_max_minor",
		"created_from", "created_to", "deadline_before")
	statuses := q.Enums("status", AllStatuses)
	payer := q.UUID("payer_bank_id")
	payee := q.UUID("payee_bank_id")
	bankID := q.UUID("bank_id")
	ref := q.String("external_ref", 100)
	prioMin := q.Int("priority_min", 1, 5)
	prioMax := q.Int("priority_max", 1, 5)
	amtMin := q.Int("amount_min_minor", 1, MaxAmountMinor)
	amtMax := q.Int("amount_max_minor", 1, MaxAmountMinor)
	from := q.Time("created_from")
	to := q.Time("created_to")
	deadlineBefore := q.Time("deadline_before")
	page := q.Page()
	if prioMin != nil && prioMax != nil {
		q.Check(*prioMin <= *prioMax, "priority_min", "must not be greater than priority_max")
	}
	if amtMin != nil && amtMax != nil {
		q.Check(*amtMin <= *amtMax, "amount_min_minor", "must not be greater than amount_max_minor")
	}
	if from != nil && to != nil {
		q.Check(from.Before(*to), "created_from", "must be before created_to")
	}
	if err := q.Err(); err != nil {
		return err
	}

	var where db.Where
	if len(statuses) > 0 {
		where.Add("status = ANY(" + where.Arg(statuses) + ")")
	}
	if payer != nil {
		where.Add("payer_bank_id = " + where.Arg(*payer))
	}
	if payee != nil {
		where.Add("payee_bank_id = " + where.Arg(*payee))
	}
	if bankID != nil {
		p := where.Arg(*bankID)
		where.Add("(payer_bank_id = " + p + " OR payee_bank_id = " + p + ")")
	}
	if ref != nil {
		where.Add("external_ref = " + where.Arg(*ref))
	}
	if prioMin != nil {
		where.Add("priority >= " + where.Arg(*prioMin))
	}
	if prioMax != nil {
		where.Add("priority <= " + where.Arg(*prioMax))
	}
	if amtMin != nil {
		where.Add("amount_minor >= " + where.Arg(*amtMin))
	}
	if amtMax != nil {
		where.Add("amount_minor <= " + where.Arg(*amtMax))
	}
	if from != nil {
		where.Add("created_at >= " + where.Arg(*from))
	}
	if to != nil {
		where.Add("created_at < " + where.Arg(*to))
	}
	if deadlineBefore != nil {
		where.Add("deadline_at < " + where.Arg(*deadlineBefore))
	}
	if page.After != nil {
		where.Add("(created_at, id) < (" + where.Arg(page.After.CreatedAt) + ", " + where.Arg(page.After.ID) + ")")
	}

	rows, err := h.pool.Query(r.Context(), `SELECT `+columns+` FROM payments`+where.SQL()+
		` ORDER BY created_at DESC, id DESC LIMIT `+where.Arg(page.Limit+1), where.Args()...)
	if err != nil {
		return err
	}
	defer rows.Close()
	out := []Payment{}
	for rows.Next() {
		p, err := scan(rows)
		if err != nil {
			return err
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	api.WriteJSON(w, http.StatusOK, api.NewList(out, page.Limit, func(p Payment) api.Cursor {
		return api.Cursor{CreatedAt: p.CreatedAt, ID: p.ID}
	}))
	return nil
}
