package settlement

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/clearset/backend/internal/api"
	"github.com/clearset/backend/internal/db"
	"github.com/clearset/backend/internal/payment"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Handler struct {
	pool   *pgxpool.Pool
	logger *slog.Logger
}

func Register(mux *http.ServeMux, pool *pgxpool.Pool, logger *slog.Logger) {
	h := &Handler{pool: pool, logger: logger}
	mux.HandleFunc("GET /api/v1/settlement/queue", api.Handler(logger, h.queue))
	mux.HandleFunc("GET /api/v1/payments/{id}/attempts", api.Handler(logger, h.attempts))
}

const attemptColumns = `a.id, a.seq, a.batch_id, a.payment_id, a.attempt_no, a.pass_no, a.result, a.reason, a.created_at`

// Attempts returns every settlement attempt of a payment in execution order
// (seq), or 404 if the payment does not exist.
func Attempts(ctx context.Context, q db.DBTX, paymentID string) ([]Attempt, error) {
	if _, err := payment.Get(ctx, q, paymentID); err != nil {
		return nil, err
	}
	rows, err := q.Query(ctx, `SELECT `+attemptColumns+` FROM settlement_attempts a WHERE a.payment_id = $1 ORDER BY a.seq`, paymentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Attempt{}
	for rows.Next() {
		var a Attempt
		if err := rows.Scan(&a.ID, &a.Seq, &a.BatchID, &a.PaymentID, &a.AttemptNo, &a.PassNo, &a.Result, &a.Reason, &a.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

type attemptsResponse struct {
	PaymentID string    `json:"payment_id"`
	Data      []Attempt `json:"data"`
}

func (h *Handler) attempts(w http.ResponseWriter, r *http.Request) error {
	id, err := api.PathUUID(r, "id")
	if err != nil {
		return err
	}
	as, err := Attempts(r.Context(), h.pool, id)
	if err != nil {
		return err
	}
	api.WriteJSON(w, http.StatusOK, attemptsResponse{PaymentID: id, Data: as})
	return nil
}

// QueueItem is a payment waiting for settlement (QUEUED or DELAYED), with its
// most recent attempt (null if never attempted) and the open batch holding it
// (null if none).
type QueueItem struct {
	payment.Payment
	LatestAttempt *Attempt `json:"latest_attempt"`
	OpenBatchID   *string  `json:"open_batch_id"`
}

// queue lists QUEUED and DELAYED payments, oldest first (the order they
// entered the queue), with keyset pagination on (created_at, id).
// Filters: status (repeatable: QUEUED, DELAYED), bank_id (payer or payee).
func (h *Handler) queue(w http.ResponseWriter, r *http.Request) error {
	q := api.NewQuery(r)
	q.AllowOnly("status", "bank_id")
	statuses := q.Enums("status", []string{payment.StatusQueued, payment.StatusDelayed})
	bankID := q.UUID("bank_id")
	page := q.Page()
	if err := q.Err(); err != nil {
		return err
	}
	if len(statuses) == 0 {
		statuses = []string{payment.StatusQueued, payment.StatusDelayed}
	}
	var where db.Where
	where.Add("payments.status = ANY(" + where.Arg(statuses) + ")")
	if bankID != nil {
		arg := where.Arg(*bankID)
		where.Add("(payments.payer_bank_id = " + arg + " OR payments.payee_bank_id = " + arg + ")")
	}
	if page.After != nil {
		where.Add("(payments.created_at, payments.id) > (" + where.Arg(page.After.CreatedAt) + ", " + where.Arg(page.After.ID) + ")")
	}
	rows, err := h.pool.Query(r.Context(), `SELECT `+payment.Columns+` FROM payments`+where.SQL()+
		` ORDER BY payments.created_at, payments.id LIMIT `+where.Arg(page.Limit+1), where.Args()...)
	if err != nil {
		return err
	}
	out := []QueueItem{}
	ids := []string{}
	for rows.Next() {
		p, err := payment.Scan(rows)
		if err != nil {
			rows.Close()
			return err
		}
		out = append(out, QueueItem{Payment: p})
		ids = append(ids, p.ID)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if err := h.attachQueueState(r.Context(), out, ids); err != nil {
		return err
	}
	api.WriteJSON(w, http.StatusOK, api.NewList(out, page.Limit, func(it QueueItem) api.Cursor {
		return api.Cursor{CreatedAt: it.CreatedAt, ID: it.ID}
	}))
	return nil
}

// attachQueueState fills each item's latest attempt and open batch, with one
// query for the whole page.
func (h *Handler) attachQueueState(ctx context.Context, items []QueueItem, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	index := make(map[string]int, len(ids))
	for i, id := range ids {
		index[id] = i
	}
	rows, err := h.pool.Query(ctx, `SELECT p.id, ob.batch_id, `+attemptColumns+`
		FROM unnest($1::uuid[]) AS p(id)
		LEFT JOIN LATERAL (SELECT * FROM settlement_attempts x WHERE x.payment_id = p.id ORDER BY x.seq DESC LIMIT 1) a ON TRUE
		LEFT JOIN LATERAL (SELECT bp.batch_id FROM batch_payments bp JOIN settlement_batches b ON b.id = bp.batch_id
			WHERE bp.payment_id = p.id AND b.status IN ('CREATED', 'CALCULATED', 'RUNNING')) ob ON TRUE`, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var pid string
		var openBatch, aID, aBatch, aPayment, aResult, aReason *string
		var aSeq *int64
		var aNo, aPass *int
		var aAt *time.Time
		if err := rows.Scan(&pid, &openBatch, &aID, &aSeq, &aBatch, &aPayment, &aNo, &aPass, &aResult, &aReason, &aAt); err != nil {
			return err
		}
		it := &items[index[pid]]
		it.OpenBatchID = openBatch
		if aID != nil {
			it.LatestAttempt = &Attempt{ID: *aID, Seq: *aSeq, BatchID: *aBatch, PaymentID: *aPayment, AttemptNo: *aNo,
				PassNo: *aPass, Result: *aResult, Reason: aReason, CreatedAt: *aAt}
		}
	}
	return rows.Err()
}
