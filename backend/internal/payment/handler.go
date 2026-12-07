package payment

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/clearset/backend/internal/api"
	"github.com/clearset/backend/internal/audit"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Handler struct {
	pool   *pgxpool.Pool
	logger *slog.Logger
	now    func() time.Time
}

func Register(mux *http.ServeMux, pool *pgxpool.Pool, logger *slog.Logger) {
	h := &Handler{pool: pool, logger: logger, now: time.Now}
	mux.HandleFunc("POST /api/v1/payments", api.Handler(logger, h.create))
	mux.HandleFunc("GET /api/v1/payments", api.Handler(logger, h.list))
	mux.HandleFunc("GET /api/v1/payments/{id}", api.Handler(logger, h.get))
	mux.HandleFunc("GET /api/v1/payments/{id}/history", api.Handler(logger, h.history))
	mux.HandleFunc("POST /api/v1/payments/{id}/actions", api.Handler(logger, h.action))
}

func (h *Handler) create(w http.ResponseWriter, r *http.Request) error {
	key := r.Header.Get("Idempotency-Key")
	if key == "" {
		return api.NewError(http.StatusBadRequest, "idempotency_key_required",
			"the Idempotency-Key header is required for POST /payments")
	}
	if !idempotencyKeyRe.MatchString(key) {
		return api.NewError(http.StatusBadRequest, "idempotency_key_invalid",
			"Idempotency-Key must be 1 to 255 printable ASCII characters without spaces")
	}

	var req createRequest
	if err := api.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	np, err := normalize(req)
	if err != nil {
		return err
	}
	hash := fingerprint(r.Method, r.URL.Path, np)

	var p Payment
	var replayed bool
	err = pgx.BeginFunc(r.Context(), h.pool, func(tx pgx.Tx) error {
		var err error
		p, replayed, err = create(r.Context(), tx, key, hash, np, h.now())
		return err
	})
	if err != nil {
		return err
	}
	w.Header().Set("Location", "/api/v1/payments/"+p.ID)
	if replayed {
		w.Header().Set("Idempotency-Replayed", "true")
	}
	api.WriteJSON(w, http.StatusCreated, p)
	return nil
}

func (h *Handler) get(w http.ResponseWriter, r *http.Request) error {
	id, err := api.PathUUID(r, "id")
	if err != nil {
		return err
	}
	p, err := Get(r.Context(), h.pool, id)
	if err != nil {
		return err
	}
	api.WriteJSON(w, http.StatusOK, p)
	return nil
}

type historyResponse struct {
	PaymentID string         `json:"payment_id"`
	Events    []HistoryEvent `json:"events"`
}

func (h *Handler) history(w http.ResponseWriter, r *http.Request) error {
	id, err := api.PathUUID(r, "id")
	if err != nil {
		return err
	}
	events, err := History(r.Context(), h.pool, id)
	if err != nil {
		return err
	}
	api.WriteJSON(w, http.StatusOK, historyResponse{PaymentID: id, Events: events})
	return nil
}

// ---- operator actions -------------------------------------------------------------

type actionRequest struct {
	Action string `json:"action"`
	Reason string `json:"reason"`
}

func (h *Handler) action(w http.ResponseWriter, r *http.Request) error {
	id, err := api.PathUUID(r, "id")
	if err != nil {
		return err
	}
	var req actionRequest
	if err := api.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	action := strings.ToUpper(strings.TrimSpace(req.Action))
	reason := strings.TrimSpace(req.Reason)

	var v api.Validator
	if _, known := actionRules[action]; !known {
		v.Add("action", "must be one of "+strings.Join(Actions, ", "))
	}
	n := len([]rune(reason))
	v.Check(n >= 1 && n <= 500, "reason", "must be 1 to 500 characters")
	if err := v.Err(); err != nil {
		return err
	}

	var p Payment
	err = pgx.BeginFunc(r.Context(), h.pool, func(tx pgx.Tx) error {
		var err error
		p, err = ApplyAction(r.Context(), tx, id, action, reason, actorFrom(r))
		return err
	})
	if err != nil {
		return err
	}
	api.WriteJSON(w, http.StatusOK, p)
	return nil
}

// actorFrom identifies who acted. There is no authentication yet (later phase).
func actorFrom(*http.Request) string { return audit.ActorUnauthenticated }

// ApplyAction applies an operator action (HOLD, RELEASE, CANCEL) inside tx.
// It takes no FOR UPDATE: Transition's conditional UPDATE waits for any
// transaction holding the row and then fails with stale_status if the status
// changed meanwhile (for example, the settlement engine settled it).
func ApplyAction(ctx context.Context, tx pgx.Tx, id, action, reason, actor string) (Payment, error) {
	current, err := Get(ctx, tx, id)
	if err != nil {
		return Payment{}, err
	}
	to, ok := ActionTarget(action, current.Status)
	if !ok {
		return Payment{}, api.NewError(http.StatusConflict, "transition_not_allowed",
			action+" is not available for a payment in status "+current.Status).
			WithDetails(map[string]any{"action": action, "status": current.Status})
	}
	return Transition(ctx, tx, id, current.Status, to, &reason, TriggerOperatorAction+":"+action, actor)
}
