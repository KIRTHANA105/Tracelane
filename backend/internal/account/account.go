// Package account manages simulated bank settlement accounts. Balances are
// never written here: accounts open at zero and balances change only through
// ledger entries (a database trigger applies them; see migration 000009).
package account

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/clearset/backend/internal/api"
	"github.com/clearset/backend/internal/audit"
	"github.com/clearset/backend/internal/db"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// SupportedCurrencies lists currencies accepted in this phase.
var SupportedCurrencies = []string{"INR"}

type Account struct {
	ID                    string    `json:"id"`
	BankID                string    `json:"bank_id"`
	Currency              string    `json:"currency"`
	Kind                  string    `json:"kind"` // PARTICIPANT or FUNDING_SOURCE
	AvailableBalanceMinor int64     `json:"available_balance_minor"`
	ReservedBalanceMinor  int64     `json:"reserved_balance_minor"`
	CreatedAt             time.Time `json:"created_at"`
}

const columns = `id, bank_id, currency, kind, available_balance, reserved_balance, created_at`

func scan(row pgx.Row) (Account, error) {
	var a Account
	err := row.Scan(&a.ID, &a.BankID, &a.Currency, &a.Kind, &a.AvailableBalanceMinor, &a.ReservedBalanceMinor, &a.CreatedAt)
	return a, err
}

func scanAll(rows pgx.Rows, err error) ([]Account, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Account{}
	for rows.Next() {
		a, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// Get returns one account or a 404.
func Get(ctx context.Context, q db.DBTX, id string) (Account, error) {
	a, err := scan(q.QueryRow(ctx, `SELECT `+columns+` FROM accounts WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Account{}, api.NotFound("account_not_found", "account not found")
	}
	return a, err
}

// ListByBank returns all accounts of one bank, oldest first.
func ListByBank(ctx context.Context, q db.DBTX, bankID string) ([]Account, error) {
	return scanAll(q.Query(ctx, `SELECT `+columns+` FROM accounts WHERE bank_id = $1 ORDER BY created_at, id`, bankID))
}

// ---- HTTP ----------------------------------------------------------------------

type Handler struct {
	pool   *pgxpool.Pool
	logger *slog.Logger
}

func Register(mux *http.ServeMux, pool *pgxpool.Pool, logger *slog.Logger) {
	h := &Handler{pool: pool, logger: logger}
	mux.HandleFunc("POST /api/v1/accounts", api.Handler(logger, h.create))
	mux.HandleFunc("GET /api/v1/accounts", api.Handler(logger, h.list))
	mux.HandleFunc("GET /api/v1/accounts/{id}", api.Handler(logger, h.get))
}

type createRequest struct {
	BankID   string `json:"bank_id"`
	Currency string `json:"currency"`
}

func (h *Handler) create(w http.ResponseWriter, r *http.Request) error {
	var req createRequest
	if err := api.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	req.BankID = strings.ToLower(strings.TrimSpace(req.BankID))
	req.Currency = strings.ToUpper(strings.TrimSpace(req.Currency))

	var v api.Validator
	v.Check(api.IsUUID(req.BankID), "bank_id", "must be a UUID")
	v.Check(req.Currency == "INR", "currency", "only INR is supported")
	if err := v.Err(); err != nil {
		return err
	}

	var created Account
	err := pgx.BeginFunc(r.Context(), h.pool, func(tx pgx.Tx) error {
		var system bool
		err := tx.QueryRow(r.Context(), `SELECT is_system FROM banks WHERE id = $1`, req.BankID).Scan(&system)
		if errors.Is(err, pgx.ErrNoRows) {
			return api.NewError(http.StatusUnprocessableEntity, "bank_not_found", "bank_id does not refer to an existing bank")
		}
		if err != nil {
			return err
		}
		if system {
			return api.NewError(http.StatusUnprocessableEntity, "system_bank_not_allowed",
				"the simulated funding source bank cannot get new accounts")
		}
		created, err = scan(tx.QueryRow(r.Context(),
			`INSERT INTO accounts (bank_id, currency) VALUES ($1, $2) RETURNING `+columns, req.BankID, req.Currency))
		if err != nil {
			return err
		}
		return audit.Record(r.Context(), tx, audit.Event{
			Actor: audit.ActorUnauthenticated, Action: "ACCOUNT_CREATED",
			EntityType: "account", EntityID: created.ID, After: created,
		})
	})
	if err != nil {
		switch code, constraint, _ := api.PgConstraint(err); {
		case code == "23503":
			return api.NewError(http.StatusUnprocessableEntity, "bank_not_found", "bank_id does not refer to an existing bank")
		case code == "23505" && constraint == "accounts_bank_currency_key":
			return api.NewError(http.StatusConflict, "account_exists", "this bank already has an account in this currency")
		}
		return err
	}
	w.Header().Set("Location", "/api/v1/accounts/"+created.ID)
	api.WriteJSON(w, http.StatusCreated, created)
	return nil
}

func (h *Handler) get(w http.ResponseWriter, r *http.Request) error {
	id, err := api.PathUUID(r, "id")
	if err != nil {
		return err
	}
	a, err := Get(r.Context(), h.pool, id)
	if err != nil {
		return err
	}
	api.WriteJSON(w, http.StatusOK, a)
	return nil
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) error {
	q := api.NewQuery(r)
	q.AllowOnly("bank_id", "currency")
	bankID := q.UUID("bank_id")
	currency := q.Enum("currency", SupportedCurrencies)
	page := q.Page()
	if err := q.Err(); err != nil {
		return err
	}

	var where db.Where
	if bankID != nil {
		where.Add("bank_id = " + where.Arg(*bankID))
	}
	if currency != nil {
		where.Add("currency = " + where.Arg(*currency))
	}
	if page.After != nil {
		where.Add("(created_at, id) < (" + where.Arg(page.After.CreatedAt) + ", " + where.Arg(page.After.ID) + ")")
	}
	sql := `SELECT ` + columns + ` FROM accounts` + where.SQL() +
		` ORDER BY created_at DESC, id DESC LIMIT ` + where.Arg(page.Limit+1)
	rows, err := scanAll(h.pool.Query(r.Context(), sql, where.Args()...))
	if err != nil {
		return err
	}
	api.WriteJSON(w, http.StatusOK, api.NewList(rows, page.Limit, func(a Account) api.Cursor {
		return api.Cursor{CreatedAt: a.CreatedAt, ID: a.ID}
	}))
	return nil
}
