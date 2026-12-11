package ledger

import (
	"log/slog"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/clearset/backend/internal/account"
	"github.com/clearset/backend/internal/api"
	"github.com/clearset/backend/internal/audit"
	"github.com/clearset/backend/internal/db"
	"github.com/clearset/backend/internal/idempotency"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Handler struct {
	pool   *pgxpool.Pool
	logger *slog.Logger
}

func Register(mux *http.ServeMux, pool *pgxpool.Pool, logger *slog.Logger) {
	h := &Handler{pool: pool, logger: logger}
	mux.HandleFunc("POST /api/v1/accounts/{id}/liquidity", api.Handler(logger, h.liquidity))
	mux.HandleFunc("GET /api/v1/settlement/ledger", api.Handler(logger, h.list))
	mux.HandleFunc("GET /api/v1/settlement/ledger/{id}", api.Handler(logger, h.get))
	mux.HandleFunc("POST /api/v1/settlement/ledger/{id}/compensate", api.Handler(logger, h.compensate))
}

func checkReason(v *api.Validator, reason string) {
	n := utf8.RuneCountInString(reason)
	v.Check(n >= 1 && n <= 500, "reason", "must be 1 to 500 characters")
}

// ---- POST /accounts/{id}/liquidity -------------------------------------------------

type liquidityRequest struct {
	Direction   string `json:"direction"`
	AmountMinor *int64 `json:"amount_minor"`
	Reason      string `json:"reason"`
}

// liquidityFingerprint is the normalised request the idempotency fingerprint
// covers (fixed field order). The account id is part of the path.
type liquidityFingerprint struct {
	Direction   string `json:"direction"`
	AmountMinor int64  `json:"amount_minor"`
	Reason      string `json:"reason"`
}

// LiquidityResult is the response of a liquidity adjustment. On a replay the
// ledger transaction is the original one and account shows the current state.
type LiquidityResult struct {
	LedgerTransaction Transaction     `json:"ledger_transaction"`
	Account           account.Account `json:"account"`
}

func (h *Handler) liquidity(w http.ResponseWriter, r *http.Request) error {
	key, err := idempotency.KeyFromRequest(r, "POST /accounts/{id}/liquidity")
	if err != nil {
		return err
	}
	accountID, err := api.PathUUID(r, "id")
	if err != nil {
		return err
	}
	var req liquidityRequest
	if err := api.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	n := liquidityFingerprint{Direction: strings.ToUpper(strings.TrimSpace(req.Direction)), Reason: strings.TrimSpace(req.Reason)}
	var v api.Validator
	v.Check(n.Direction == TopUp || n.Direction == Withdraw, "direction", "must be TOP_UP or WITHDRAW")
	switch {
	case req.AmountMinor == nil:
		v.Add("amount_minor", "is required (integer minor units, e.g. paise)")
	case *req.AmountMinor <= 0 || *req.AmountMinor > MaxAmountMinor:
		v.Add("amount_minor", "must be 1 to 10^15")
	default:
		n.AmountMinor = *req.AmountMinor
	}
	checkReason(&v, n.Reason)
	if err := v.Err(); err != nil {
		return err
	}
	hash := idempotency.Fingerprint(http.MethodPost, "/api/v1/accounts/"+accountID+"/liquidity", n)

	var res LiquidityResult
	replayed := false
	err = pgx.BeginFunc(r.Context(), h.pool, func(tx pgx.Tx) error {
		ctx := r.Context()
		// The key is claimed in this transaction: if anything below fails
		// (overdraw, missing account) the rollback removes it, so a failed
		// request never consumes a key.
		ref, err := idempotency.Claim(ctx, tx, key, hash)
		if err != nil {
			return err
		}
		if ref != nil {
			replayed = true
			if res.LedgerTransaction, err = Get(ctx, tx, *ref); err != nil {
				return err
			}
		} else {
			res.LedgerTransaction, err = AdjustLiquidity(ctx, tx, LiquidityChange{AccountID: accountID,
				Direction: n.Direction, AmountMinor: n.AmountMinor, Reason: n.Reason})
			if err != nil {
				return err
			}
			if err := audit.Record(ctx, tx, audit.Event{Actor: audit.ActorUnauthenticated, Action: "LIQUIDITY_ADJUSTED",
				EntityType: "account", EntityID: accountID, After: map[string]any{
					"ledger_transaction_id": res.LedgerTransaction.ID, "direction": n.Direction,
					"amount_minor": n.AmountMinor, "reason": n.Reason}}); err != nil {
				return err
			}
			if err := idempotency.Complete(ctx, tx, key, res.LedgerTransaction.ID); err != nil {
				return err
			}
		}
		res.Account, err = account.Get(ctx, tx, accountID)
		return err
	})
	if err != nil {
		return err
	}
	if replayed {
		w.Header().Set(idempotency.ReplayedHeader, "true")
	}
	w.Header().Set("Location", "/api/v1/settlement/ledger/"+res.LedgerTransaction.ID)
	api.WriteJSON(w, http.StatusCreated, res)
	return nil
}

// ---- POST /settlement/ledger/{id}/compensate ------------------------------------------

type compensateRequest struct {
	Reason string `json:"reason"`
}

func (h *Handler) compensate(w http.ResponseWriter, r *http.Request) error {
	id, err := api.PathUUID(r, "id")
	if err != nil {
		return err
	}
	var req compensateRequest
	if err := api.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	reason := strings.TrimSpace(req.Reason)
	var v api.Validator
	checkReason(&v, reason)
	if err := v.Err(); err != nil {
		return err
	}
	var comp Transaction
	err = pgx.BeginFunc(r.Context(), h.pool, func(tx pgx.Tx) error {
		var err error
		if comp, err = Compensate(r.Context(), tx, id, reason, audit.ActorUnauthenticated); err != nil {
			return err
		}
		return audit.Record(r.Context(), tx, audit.Event{Actor: audit.ActorUnauthenticated, Action: "LEDGER_COMPENSATED",
			EntityType: "ledger_transaction", EntityID: id,
			After: map[string]any{"compensation_id": comp.ID, "reason": reason}})
	})
	if err != nil {
		return err
	}
	w.Header().Set("Location", "/api/v1/settlement/ledger/"+comp.ID)
	api.WriteJSON(w, http.StatusCreated, comp)
	return nil
}

// ---- GET /settlement/ledger, /settlement/ledger/{id} -----------------------------------

func (h *Handler) get(w http.ResponseWriter, r *http.Request) error {
	id, err := api.PathUUID(r, "id")
	if err != nil {
		return err
	}
	t, err := Get(r.Context(), h.pool, id)
	if err != nil {
		return err
	}
	api.WriteJSON(w, http.StatusOK, t)
	return nil
}

// list returns ledger transactions newest first, with keyset pagination on
// (created_at, id). Filters: account_id (any entry on that account),
// payment_id, type (repeatable).
func (h *Handler) list(w http.ResponseWriter, r *http.Request) error {
	q := api.NewQuery(r)
	q.AllowOnly("account_id", "payment_id", "type")
	accountID := q.UUID("account_id")
	paymentID := q.UUID("payment_id")
	types := q.Enums("type", Types)
	page := q.Page()
	if err := q.Err(); err != nil {
		return err
	}
	var where db.Where
	where.Add("TRUE")
	if accountID != nil {
		where.Add("EXISTS (SELECT 1 FROM ledger_entries e WHERE e.ledger_transaction_id = t.id AND e.account_id = " + where.Arg(*accountID) + ")")
	}
	if paymentID != nil {
		where.Add("t.payment_id = " + where.Arg(*paymentID))
	}
	if len(types) > 0 {
		where.Add("t.transaction_type = ANY(" + where.Arg(types) + ")")
	}
	if page.After != nil {
		where.Add("(t.created_at, t.id) < (" + where.Arg(page.After.CreatedAt) + ", " + where.Arg(page.After.ID) + ")")
	}
	cond := strings.TrimPrefix(where.SQL(), " WHERE ") +
		" ORDER BY t.created_at DESC, t.id DESC LIMIT " + where.Arg(page.Limit+1)
	ts, err := List(r.Context(), h.pool, cond, where.Args())
	if err != nil {
		return err
	}
	api.WriteJSON(w, http.StatusOK, api.NewList(ts, page.Limit, func(t Transaction) api.Cursor {
		return api.Cursor{CreatedAt: t.CreatedAt, ID: t.ID}
	}))
	return nil
}
