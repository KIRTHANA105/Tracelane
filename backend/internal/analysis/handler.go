package analysis

import (
	"context"
	"log/slog"
	"net/http"
	"strings"

	"github.com/clearset/backend/internal/api"
	"github.com/clearset/backend/internal/payment"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Handler struct {
	pool   *pgxpool.Pool
	logger *slog.Logger
	client *Client
}

func Register(mux *http.ServeMux, pool *pgxpool.Pool, logger *slog.Logger, client *Client) {
	h := &Handler{pool: pool, logger: logger, client: client}
	mux.HandleFunc("GET /api/v1/analysis/network", api.Handler(logger, h.network))
	mux.HandleFunc("GET /api/v1/analysis/affected-payments", api.Handler(logger, h.affected))
	mux.HandleFunc("GET /api/v1/analysis/banks/{id}/exposure", api.Handler(logger, h.exposure))
}

// snapshot runs check (which may return a 404 or 422) and reads the snapshot
// in the same transaction, so both see the same instant. The transaction, and
// its pool connection, end before the analysis service is called.
func (h *Handler) snapshot(ctx context.Context, sel Selection, check func(context.Context, pgx.Tx) error) (Snapshot, error) {
	var s Snapshot
	err := InSnapshotTx(ctx, h.pool, func(tx pgx.Tx) error {
		if check != nil {
			if err := check(ctx, tx); err != nil {
				return err
			}
		}
		var err error
		s, err = ReadSnapshot(ctx, tx, sel)
		return err
	})
	return s, err
}

func (h *Handler) forward(w http.ResponseWriter, r *http.Request, path string, body any) error {
	out, err := h.client.Post(r.Context(), path, body)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(out)
	return nil
}

// addableStatuses: closed payments that ?status= can add to the network view.
var addableStatuses = []string{payment.StatusReceived, payment.StatusSettled, payment.StatusRejected}

// network returns every bank with the open and FAILED payments between them.
// Open payments are always included, because balances, liquidity flags and
// cycles would be wrong without them; status adds closed ones for display.
func (h *Handler) network(w http.ResponseWriter, r *http.Request) error {
	q := api.NewQuery(r)
	rejectPaging(q, r)
	q.AllowOnly("status")
	add := q.Enums("status", addableStatuses)
	if err := q.Err(); err != nil {
		return err
	}
	statuses := append(append([]string{payment.StatusFailed}, OpenStatuses...), add...)
	s, err := h.snapshot(r.Context(), Selection{Statuses: statuses}, nil)
	if err != nil {
		return err
	}
	return h.forward(w, r, "/v1/network", map[string]any{"snapshot": s})
}

func (h *Handler) affected(w http.ResponseWriter, r *http.Request) error {
	q := api.NewQuery(r)
	rejectPaging(q, r)
	q.AllowOnly("payment_id", "max_depth")
	id := q.UUID("payment_id")
	q.Check(strings.TrimSpace(r.URL.Query().Get("payment_id")) != "", "payment_id", "is required")
	depth := q.Int("max_depth", 1, 50)
	if err := q.Err(); err != nil {
		return err
	}
	pid := strings.ToLower(*id) // as PostgreSQL prints it in the snapshot
	s, err := h.snapshot(r.Context(), Selection{Statuses: OpenStatuses, PaymentID: pid}, func(ctx context.Context, tx pgx.Tx) error {
		return checkTrigger(ctx, tx, pid)
	})
	if err != nil {
		return err
	}
	return h.forward(w, r, "/v1/affected-payments", struct {
		Snapshot  Snapshot `json:"snapshot"`
		PaymentID string   `json:"payment_id"`
		MaxDepth  *int64   `json:"max_depth"`
	}{s, pid, depth})
}

func (h *Handler) exposure(w http.ResponseWriter, r *http.Request) error {
	id, err := api.PathUUID(r, "id")
	if err != nil {
		return err
	}
	q := api.NewQuery(r)
	rejectPaging(q, r)
	q.AllowOnly()
	if err := q.Err(); err != nil {
		return err
	}
	s, err := h.snapshot(r.Context(), Selection{Statuses: OpenStatuses}, func(ctx context.Context, tx pgx.Tx) error {
		return checkBank(ctx, tx, id)
	})
	if err != nil {
		return err
	}
	return h.forward(w, r, "/v1/bank-exposure", map[string]any{"snapshot": s, "bank_id": id})
}

// rejectPaging: these endpoints return the whole analysis. AllowOnly always
// accepts limit and cursor, which would be silently ignored here.
func rejectPaging(q *api.Query, r *http.Request) {
	for _, name := range []string{"limit", "cursor"} {
		q.Check(!r.URL.Query().Has(name), name, "this endpoint is not paginated")
	}
}
