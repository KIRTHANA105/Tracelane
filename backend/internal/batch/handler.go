package batch

import (
	"context"
	"log/slog"
	"net/http"
	"regexp"
	"strings"

	"github.com/clearset/backend/internal/api"
	"github.com/clearset/backend/internal/audit"
	"github.com/clearset/backend/internal/db"
	"github.com/clearset/backend/internal/planner"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Handler struct {
	pool   *pgxpool.Pool
	logger *slog.Logger
	runner *Runner
}

func Register(mux *http.ServeMux, pool *pgxpool.Pool, logger *slog.Logger, runner *Runner) {
	h := &Handler{pool: pool, logger: logger, runner: runner}
	mux.HandleFunc("POST /api/v1/clearing/batches", api.Handler(logger, h.create))
	mux.HandleFunc("GET /api/v1/clearing/batches", api.Handler(logger, h.list))
	mux.HandleFunc("GET /api/v1/clearing/batches/{id}", api.Handler(logger, h.get))
	mux.HandleFunc("POST /api/v1/clearing/batches/{id}/calculate", api.Handler(logger, h.calculate))
	mux.HandleFunc("POST /api/v1/settlement/batches/{id}/run", api.Handler(logger, h.run))
	mux.HandleFunc("GET /api/v1/settlement/batches/{id}/results", api.Handler(logger, h.results))
	mux.HandleFunc("POST /api/v1/clearing/batches/{id}/cancel", api.Handler(logger, h.cancel))
	mux.HandleFunc("POST /api/v1/settlement/batches/{id}/mark-failed", api.Handler(logger, h.markFailed))
}

type reasonRequest struct {
	Reason string `json:"reason"`
}

// withReason decodes {"reason": "..."} (1-500 characters) and runs fn in a transaction.
func (h *Handler) withReason(w http.ResponseWriter, r *http.Request, fn func(ctx context.Context, tx pgx.Tx, id, reason, actor string) (Detail, error)) error {
	id, err := api.PathUUID(r, "id")
	if err != nil {
		return err
	}
	var req reasonRequest
	if err := api.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	reason := strings.TrimSpace(req.Reason)
	var v api.Validator
	n := len([]rune(reason))
	v.Check(n >= 1 && n <= 500, "reason", "must be 1 to 500 characters")
	if err := v.Err(); err != nil {
		return err
	}
	var d Detail
	err = pgx.BeginFunc(r.Context(), h.pool, func(tx pgx.Tx) error {
		var err error
		d, err = fn(r.Context(), tx, id, reason, audit.ActorUnauthenticated)
		return err
	})
	if err != nil {
		return err
	}
	api.WriteJSON(w, http.StatusOK, d)
	return nil
}

func (h *Handler) cancel(w http.ResponseWriter, r *http.Request) error {
	return h.withReason(w, r, Cancel)
}

func (h *Handler) markFailed(w http.ResponseWriter, r *http.Request) error {
	return h.withReason(w, r, MarkFailed)
}

var batchRefRe = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,100}$`)

type createRequest struct {
	Strategy   string   `json:"strategy"`
	BatchRef   *string  `json:"batch_ref"`
	PaymentIDs []string `json:"payment_ids"`
}

func (h *Handler) create(w http.ResponseWriter, r *http.Request) error {
	var req createRequest
	if err := api.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	var v api.Validator
	strategy := strings.ToUpper(strings.TrimSpace(req.Strategy))
	known := false
	for _, s := range planner.Strategies {
		known = known || s == strategy
	}
	v.Check(known, "strategy", "must be one of "+strings.Join(planner.Strategies, ", "))
	if req.BatchRef != nil {
		ref := strings.TrimSpace(*req.BatchRef)
		v.Check(batchRefRe.MatchString(ref), "batch_ref", "must be 1 to 100 letters, digits or . _ : -")
		req.BatchRef = &ref
	}
	if req.PaymentIDs != nil {
		v.Check(len(req.PaymentIDs) >= 1 && len(req.PaymentIDs) <= MaxPayments, "payment_ids",
			"must list 1 to 1000 payment ids (omit it to take every eligible payment)")
		seen := map[string]bool{}
		for i, id := range req.PaymentIDs {
			id = strings.ToLower(strings.TrimSpace(id))
			req.PaymentIDs[i] = id
			if !api.IsUUID(id) {
				v.Add("payment_ids", "every entry must be a UUID")
				break
			}
			if seen[id] {
				v.Add("payment_ids", "must not contain duplicates")
				break
			}
			seen[id] = true
		}
	}
	if err := v.Err(); err != nil {
		return err
	}
	var d Detail
	err := pgx.BeginFunc(r.Context(), h.pool, func(tx pgx.Tx) error {
		var err error
		d, err = Create(r.Context(), tx, CreateRequest{Strategy: strategy, BatchRef: req.BatchRef, PaymentIDs: req.PaymentIDs},
			audit.ActorUnauthenticated)
		return err
	})
	if err != nil {
		return err
	}
	w.Header().Set("Location", "/api/v1/clearing/batches/"+d.ID)
	api.WriteJSON(w, http.StatusCreated, d)
	return nil
}

func (h *Handler) get(w http.ResponseWriter, r *http.Request) error {
	id, err := api.PathUUID(r, "id")
	if err != nil {
		return err
	}
	d, err := Get(r.Context(), h.pool, id)
	if err != nil {
		return err
	}
	api.WriteJSON(w, http.StatusOK, d)
	return nil
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) error {
	q := api.NewQuery(r)
	q.AllowOnly("status", "strategy")
	statuses := q.Enums("status", Statuses)
	strategies := q.Enums("strategy", planner.Strategies)
	page := q.Page()
	if err := q.Err(); err != nil {
		return err
	}
	var where db.Where
	if len(statuses) > 0 {
		where.Add("b.status = ANY(" + where.Arg(statuses) + ")")
	}
	if len(strategies) > 0 {
		where.Add("b.strategy = ANY(" + where.Arg(strategies) + ")")
	}
	if page.After != nil {
		where.Add("(b.created_at, b.id) < (" + where.Arg(page.After.CreatedAt) + ", " + where.Arg(page.After.ID) + ")")
	}
	rows, err := h.pool.Query(r.Context(), `SELECT `+batchColumns+` FROM settlement_batches b`+where.SQL()+
		` ORDER BY b.created_at DESC, b.id DESC LIMIT `+where.Arg(page.Limit+1), where.Args()...)
	if err != nil {
		return err
	}
	defer rows.Close()
	out := []Batch{}
	for rows.Next() {
		b, err := scanBatch(rows)
		if err != nil {
			return err
		}
		out = append(out, b)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	api.WriteJSON(w, http.StatusOK, api.NewList(out, page.Limit, func(b Batch) api.Cursor {
		return api.Cursor{CreatedAt: b.CreatedAt, ID: b.ID}
	}))
	return nil
}

func (h *Handler) calculate(w http.ResponseWriter, r *http.Request) error {
	id, err := api.PathUUID(r, "id")
	if err != nil {
		return err
	}
	var d Detail
	err = pgx.BeginFunc(r.Context(), h.pool, func(tx pgx.Tx) error {
		var err error
		d, err = Calculate(r.Context(), tx, id, audit.ActorUnauthenticated)
		return err
	})
	if err != nil {
		return err
	}
	api.WriteJSON(w, http.StatusOK, d)
	return nil
}

func (h *Handler) run(w http.ResponseWriter, r *http.Request) error {
	id, err := api.PathUUID(r, "id")
	if err != nil {
		return err
	}
	// 202: the run continues in the background, independent of this request.
	// Progress: GET /clearing/batches/{id} (RUNNING -> COMPLETED | FAILED) and
	// GET /settlement/batches/{id}/results.
	d, err := h.runner.Start(r.Context(), id, audit.ActorUnauthenticated)
	if err != nil {
		return err
	}
	w.Header().Set("Location", "/api/v1/clearing/batches/"+id)
	api.WriteJSON(w, http.StatusAccepted, d)
	return nil
}

func (h *Handler) results(w http.ResponseWriter, r *http.Request) error {
	id, err := api.PathUUID(r, "id")
	if err != nil {
		return err
	}
	res, err := GetResults(r.Context(), h.pool, id)
	if err != nil {
		return err
	}
	api.WriteJSON(w, http.StatusOK, res)
	return nil
}
