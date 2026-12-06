// Package bank manages fictional (simulated) banks.
package bank

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/clearset/backend/internal/account"
	"github.com/clearset/backend/internal/api"
	"github.com/clearset/backend/internal/audit"
	"github.com/clearset/backend/internal/db"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	StatusActive  = "ACTIVE"
	StatusPaused  = "PAUSED"
	StatusOffline = "OFFLINE"
)

var Statuses = []string{StatusActive, StatusPaused, StatusOffline}

var bankCodeRe = regexp.MustCompile(`^[A-Z0-9]{4,11}$`)

type Bank struct {
	ID        string    `json:"id"`
	BankCode  string    `json:"bank_code"`
	Name      string    `json:"name"`
	Status    string    `json:"status"`
	IsSystem  bool      `json:"is_system"` // the simulated funding source; never a payment party
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Detail is a bank together with its accounts.
type Detail struct {
	Bank
	Accounts []account.Account `json:"accounts"`
}

const columns = `id, bank_code, name, status, is_system, created_at, updated_at`

func scan(row pgx.Row) (Bank, error) {
	var b Bank
	err := row.Scan(&b.ID, &b.BankCode, &b.Name, &b.Status, &b.IsSystem, &b.CreatedAt, &b.UpdatedAt)
	return b, err
}

// Get returns one bank or a 404.
func Get(ctx context.Context, q db.DBTX, id string) (Bank, error) {
	b, err := scan(q.QueryRow(ctx, `SELECT `+columns+` FROM banks WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Bank{}, api.NotFound("bank_not_found", "bank not found")
	}
	return b, err
}

// ---- HTTP ----------------------------------------------------------------------

type Handler struct {
	pool   *pgxpool.Pool
	logger *slog.Logger
}

func Register(mux *http.ServeMux, pool *pgxpool.Pool, logger *slog.Logger) {
	h := &Handler{pool: pool, logger: logger}
	mux.HandleFunc("POST /api/v1/banks", api.Handler(logger, h.create))
	mux.HandleFunc("GET /api/v1/banks", api.Handler(logger, h.list))
	mux.HandleFunc("GET /api/v1/banks/{id}", api.Handler(logger, h.get))
	mux.HandleFunc("PATCH /api/v1/banks/{id}", api.Handler(logger, h.patch))
}

type createRequest struct {
	BankCode string  `json:"bank_code"`
	Name     string  `json:"name"`
	Status   *string `json:"status"`
}

func validateName(v *api.Validator, name string) {
	n := utf8.RuneCountInString(name) // characters, matching the DB's length()
	v.Check(n >= 1 && n <= 200, "name", "must be 1 to 200 characters")
}

func validateStatus(v *api.Validator, status string) {
	for _, s := range Statuses {
		if status == s {
			return
		}
	}
	v.Add("status", "must be one of "+strings.Join(Statuses, ", "))
}

func (h *Handler) create(w http.ResponseWriter, r *http.Request) error {
	var req createRequest
	if err := api.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	code := strings.ToUpper(strings.TrimSpace(req.BankCode))
	name := strings.TrimSpace(req.Name)
	status := StatusActive
	if req.Status != nil {
		status = strings.ToUpper(strings.TrimSpace(*req.Status))
	}

	var v api.Validator
	v.Check(bankCodeRe.MatchString(code), "bank_code", "must be 4 to 11 letters or digits")
	validateName(&v, name)
	validateStatus(&v, status)
	if err := v.Err(); err != nil {
		return err
	}

	var created Bank
	err := pgx.BeginFunc(r.Context(), h.pool, func(tx pgx.Tx) error {
		var err error
		created, err = scan(tx.QueryRow(r.Context(),
			`INSERT INTO banks (bank_code, name, status) VALUES ($1, $2, $3) RETURNING `+columns, code, name, status))
		if err != nil {
			return err
		}
		return audit.Record(r.Context(), tx, audit.Event{
			Actor: audit.ActorUnauthenticated, Action: "BANK_CREATED",
			EntityType: "bank", EntityID: created.ID, After: created,
		})
	})
	if err != nil {
		if c, constraint, _ := api.PgConstraint(err); c == "23505" && constraint == "banks_bank_code_key" {
			return api.NewError(http.StatusConflict, "bank_code_taken", "a bank with this bank_code already exists")
		}
		return err
	}
	w.Header().Set("Location", "/api/v1/banks/"+created.ID)
	api.WriteJSON(w, http.StatusCreated, Detail{Bank: created, Accounts: []account.Account{}})
	return nil
}

func (h *Handler) get(w http.ResponseWriter, r *http.Request) error {
	id, err := api.PathUUID(r, "id")
	if err != nil {
		return err
	}
	b, err := Get(r.Context(), h.pool, id)
	if err != nil {
		return err
	}
	accounts, err := account.ListByBank(r.Context(), h.pool, id)
	if err != nil {
		return err
	}
	api.WriteJSON(w, http.StatusOK, Detail{Bank: b, Accounts: accounts})
	return nil
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) error {
	q := api.NewQuery(r)
	q.AllowOnly("status")
	statuses := q.Enums("status", Statuses)
	page := q.Page()
	if err := q.Err(); err != nil {
		return err
	}

	var where db.Where
	if len(statuses) > 0 {
		where.Add("status = ANY(" + where.Arg(statuses) + ")")
	}
	if page.After != nil {
		where.Add("(created_at, id) < (" + where.Arg(page.After.CreatedAt) + ", " + where.Arg(page.After.ID) + ")")
	}
	rows, err := h.pool.Query(r.Context(), `SELECT `+columns+` FROM banks`+where.SQL()+
		` ORDER BY created_at DESC, id DESC LIMIT `+where.Arg(page.Limit+1), where.Args()...)
	if err != nil {
		return err
	}
	defer rows.Close()
	banks := []Bank{}
	for rows.Next() {
		b, err := scan(rows)
		if err != nil {
			return err
		}
		banks = append(banks, b)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	api.WriteJSON(w, http.StatusOK, api.NewList(banks, page.Limit, func(b Bank) api.Cursor {
		return api.Cursor{CreatedAt: b.CreatedAt, ID: b.ID}
	}))
	return nil
}

type patchRequest struct {
	Name     *string          `json:"name"`
	Status   *string          `json:"status"`
	BankCode *json.RawMessage `json:"bank_code"` // present only to give a clear error
}

func (h *Handler) patch(w http.ResponseWriter, r *http.Request) error {
	id, err := api.PathUUID(r, "id")
	if err != nil {
		return err
	}
	var req patchRequest
	if err := api.DecodeJSON(w, r, &req); err != nil {
		return err
	}

	var v api.Validator
	if req.BankCode != nil {
		v.Add("bank_code", "is immutable and cannot be changed")
	}
	if req.Name == nil && req.Status == nil && req.BankCode == nil {
		v.Add("body", "provide at least one of: name, status")
	}
	var name, status *string
	if req.Name != nil {
		n := strings.TrimSpace(*req.Name)
		validateName(&v, n)
		name = &n
	}
	if req.Status != nil {
		s := strings.ToUpper(strings.TrimSpace(*req.Status))
		validateStatus(&v, s)
		status = &s
	}
	if err := v.Err(); err != nil {
		return err
	}

	var updated Bank
	err = pgx.BeginFunc(r.Context(), h.pool, func(tx pgx.Tx) error {
		before, err := scan(tx.QueryRow(r.Context(), `SELECT `+columns+` FROM banks WHERE id = $1 FOR UPDATE`, id))
		if errors.Is(err, pgx.ErrNoRows) {
			return api.NotFound("bank_not_found", "bank not found")
		}
		if err != nil {
			return err
		}
		if before.IsSystem {
			return api.NewError(http.StatusConflict, "system_bank_immutable", "the simulated funding source bank cannot be changed")
		}
		newName, newStatus := before.Name, before.Status
		if name != nil {
			newName = *name
		}
		if status != nil {
			newStatus = *status
		}
		if newName == before.Name && newStatus == before.Status {
			updated = before // no change: nothing to write or audit
			return nil
		}
		updated, err = scan(tx.QueryRow(r.Context(),
			`UPDATE banks SET name = $2, status = $3 WHERE id = $1 RETURNING `+columns, id, newName, newStatus))
		if err != nil {
			return err
		}
		return audit.Record(r.Context(), tx, audit.Event{
			Actor: audit.ActorUnauthenticated, Action: "BANK_UPDATED",
			EntityType: "bank", EntityID: id, Before: before, After: updated,
		})
	})
	if err != nil {
		return err
	}
	api.WriteJSON(w, http.StatusOK, updated)
	return nil
}
