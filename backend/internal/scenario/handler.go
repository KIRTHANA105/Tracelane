package scenario

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/clearset/backend/internal/analysis"
	"github.com/clearset/backend/internal/api"
	"github.com/clearset/backend/internal/audit"
	"github.com/clearset/backend/internal/db"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Handler struct {
	pool   *pgxpool.Pool
	logger *slog.Logger
	client *analysis.Client
	limits Limits
	slots  chan struct{} // one token per simulation in progress
}

func Register(mux *http.ServeMux, pool *pgxpool.Pool, logger *slog.Logger, client *analysis.Client, limits Limits) {
	limits = limits.withDefaults()
	h := &Handler{pool: pool, logger: logger, client: client, limits: limits, slots: make(chan struct{}, limits.MaxConcurrent)}
	mux.HandleFunc("POST /api/v1/scenarios", api.Handler(logger, h.create))
	mux.HandleFunc("GET /api/v1/scenarios", api.Handler(logger, h.list))
	mux.HandleFunc("GET /api/v1/scenarios/{id}", api.Handler(logger, h.get))
	mux.HandleFunc("POST /api/v1/scenarios/{id}/disruptions", api.Handler(logger, h.addDisruption))
	mux.HandleFunc("POST /api/v1/scenarios/{id}/analyze", api.Handler(logger, h.analyze))
	mux.HandleFunc("POST /api/v1/scenarios/{id}/optimize", api.Handler(logger, h.optimize))
	mux.HandleFunc("GET /api/v1/scenarios/{id}/comparison", api.Handler(logger, h.comparison))
}

// acquire takes a simulation slot, or answers 429 at once: simulations are CPU-bound in the one analysis
// process, so a queue of them would only make every one of them time out.
func (h *Handler) acquire() (release func(), err error) {
	select {
	case h.slots <- struct{}{}:
		return func() { <-h.slots }, nil
	default:
		e := api.NewError(http.StatusTooManyRequests, "simulation_capacity_reached",
			fmt.Sprintf("%d simulations are already in progress; retry later", h.limits.MaxConcurrent)).
			WithDetails(map[string]any{"max_concurrent_simulations": h.limits.MaxConcurrent})
		e.RetryAfter = retryAfterSeconds
		return nil, e
	}
}

// ---- POST /scenarios ---------------------------------------------------------------

type createRequest struct {
	Name           string  `json:"name"`
	Seed           *int64  `json:"seed"`
	HorizonSlots   *int64  `json:"horizon_slots"`
	SlotMinutes    *int64  `json:"slot_minutes"`
	BaseSnapshotID *string `json:"base_snapshot_id"`
}

type newScenario struct {
	Name         string
	Seed         int64
	HorizonSlots int64
	SlotMinutes  int64
	SnapshotID   string // empty: take a new snapshot
}

func (r createRequest) validate() (newScenario, error) {
	var v api.Validator
	n := newScenario{Name: strings.TrimSpace(r.Name), HorizonSlots: 10, SlotMinutes: 60}
	l := utf8.RuneCountInString(n.Name)
	v.Check(l >= 1 && l <= 200, "name", "must be 1 to 200 characters")
	v.Check(!strings.ContainsFunc(n.Name, unicode.IsControl), "name", "must not contain control characters")
	switch {
	case r.Seed == nil:
		v.Add("seed", "is required (an integer from 0; the same snapshot, disruptions and seed give the same result)")
	case *r.Seed < 0:
		v.Add("seed", "must not be negative")
	default:
		n.Seed = *r.Seed
	}
	if r.HorizonSlots != nil {
		v.Check(*r.HorizonSlots >= 1 && *r.HorizonSlots <= maxSlots, "horizon_slots", fmt.Sprintf("must be 1 to %d", maxSlots))
		n.HorizonSlots = *r.HorizonSlots
	}
	if r.SlotMinutes != nil {
		v.Check(*r.SlotMinutes >= 1 && *r.SlotMinutes <= 1440, "slot_minutes", "must be 1 to 1440")
		n.SlotMinutes = *r.SlotMinutes
	}
	if r.BaseSnapshotID != nil {
		n.SnapshotID = strings.ToLower(strings.TrimSpace(*r.BaseSnapshotID))
		v.Check(api.IsUUID(n.SnapshotID), "base_snapshot_id", "must be a UUID")
	}
	return n, v.Err()
}

func (h *Handler) create(w http.ResponseWriter, r *http.Request) error {
	var req createRequest
	if err := api.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	n, err := req.validate()
	if err != nil {
		return err
	}
	ctx := r.Context()

	var id string
	if n.SnapshotID != "" {
		id, err = h.createOnStoredSnapshot(ctx, n)
	} else {
		id, err = h.createWithNewSnapshot(ctx, n)
	}
	if err != nil {
		return err
	}
	s, err := Get(ctx, h.pool, id)
	if err != nil {
		return err
	}
	w.Header().Set("Location", "/api/v1/scenarios/"+id)
	api.WriteJSON(w, http.StatusCreated, s)
	return nil
}

func (h *Handler) createOnStoredSnapshot(ctx context.Context, n newScenario) (string, error) {
	var id string
	err := pgx.BeginFunc(ctx, h.pool, func(tx pgx.Tx) error {
		var hash string
		err := tx.QueryRow(ctx, `SELECT content_sha256 FROM snapshots WHERE id = $1`, n.SnapshotID).Scan(&hash)
		if errors.Is(err, pgx.ErrNoRows) {
			return api.NotFound("snapshot_not_found", "snapshot not found")
		}
		if err != nil {
			return err
		}
		id, err = insertScenario(ctx, tx, n, n.SnapshotID, hash, false)
		return err
	})
	return id, err
}

// createWithNewSnapshot reads the network at one instant (a REPEATABLE READ, READ ONLY transaction, so balances
// and payment statuses agree even while batches settle), and then stores snapshot and scenario together.
func (h *Handler) createWithNewSnapshot(ctx context.Context, n newScenario) (string, error) {
	var snap analysis.Snapshot
	err := analysis.InSnapshotTx(ctx, h.pool, func(tx pgx.Tx) error {
		var err error
		snap, err = analysis.ReadSnapshot(ctx, tx, analysis.Selection{
			Statuses: analysis.OpenStatuses, MaxBanks: h.limits.MaxBanks, MaxPayments: h.limits.MaxPayments})
		return err
	})
	if err != nil {
		var e *api.Error
		if errors.As(err, &e) && e.Code == "network_too_large" {
			return "", api.NewError(http.StatusUnprocessableEntity, "network_too_large",
				"the network is too large for a scenario snapshot; nothing was stored").WithDetails(e.Details)
		}
		return "", err
	}
	// Bytes exactly as stored and as sent to the simulator: the hash and a byte-identical replay depend on it.
	content, err := json.Marshal(snap)
	if err != nil {
		return "", err
	}
	if len(content) > h.limits.MaxSnapshotBytes {
		return "", api.NewError(http.StatusUnprocessableEntity, "snapshot_too_large",
			fmt.Sprintf("the snapshot is %d bytes; the limit is %d. Nothing was stored", len(content), h.limits.MaxSnapshotBytes)).
			WithDetails(map[string]any{"max_snapshot_bytes": h.limits.MaxSnapshotBytes, "snapshot_bytes": len(content)})
	}
	hash := sha256Hex(content)

	var id string
	err = pgx.BeginFunc(ctx, h.pool, func(tx pgx.Tx) error {
		// Count and insert under one lock: two requests cannot both see "one below the cap".
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, snapshotLockKey); err != nil {
			return err
		}
		var stored int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM snapshots`).Scan(&stored); err != nil {
			return err
		}
		if stored >= h.limits.MaxSnapshots {
			return snapshotLimitReached(h.limits.MaxSnapshots, stored)
		}
		var snapshotID string
		if err := tx.QueryRow(ctx, `INSERT INTO snapshots (as_of, bank_count, payment_count, content, content_sha256)
			VALUES ($1, $2, $3, $4, $5) RETURNING id`, snap.AsOf, len(snap.Banks), len(snap.Payments), content, hash).Scan(&snapshotID); err != nil {
			return err
		}
		id, err = insertScenario(ctx, tx, n, snapshotID, hash, true)
		return err
	})
	return id, err
}

func insertScenario(ctx context.Context, tx pgx.Tx, n newScenario, snapshotID, snapshotHash string, newSnapshot bool) (string, error) {
	var id string
	if err := tx.QueryRow(ctx, `INSERT INTO scenarios (name, base_snapshot_id, seed, horizon_slots, slot_minutes)
		VALUES ($1, $2, $3, $4, $5) RETURNING id`, n.Name, snapshotID, n.Seed, n.HorizonSlots, n.SlotMinutes).Scan(&id); err != nil {
		return "", err
	}
	return id, audit.Record(ctx, tx, audit.Event{Actor: audit.ActorUnauthenticated, Action: "SCENARIO_CREATED",
		EntityType: "scenario", EntityID: id, After: map[string]any{
			"name": n.Name, "seed": n.Seed, "horizon_slots": n.HorizonSlots, "slot_minutes": n.SlotMinutes,
			"snapshot_id": snapshotID, "snapshot_sha256": snapshotHash, "new_snapshot": newSnapshot}})
}

// ---- GET /scenarios, GET /scenarios/{id} -------------------------------------------

func (h *Handler) list(w http.ResponseWriter, r *http.Request) error {
	q := api.NewQuery(r)
	q.AllowOnly()
	page := q.Page()
	if err := q.Err(); err != nil {
		return err
	}
	var where db.Where
	if page.After != nil {
		where.Add("(s.created_at, s.id) < (" + where.Arg(page.After.CreatedAt) + ", " + where.Arg(page.After.ID) + ")")
	}
	rows, err := h.pool.Query(r.Context(), `SELECT `+scenarioColumns+scenarioFrom+where.SQL()+
		` ORDER BY s.created_at DESC, s.id DESC LIMIT `+where.Arg(page.Limit+1), where.Args()...)
	if err != nil {
		return err
	}
	defer rows.Close()
	out := []Scenario{}
	for rows.Next() {
		s, err := scanScenario(rows)
		if err != nil {
			return err
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	api.WriteJSON(w, http.StatusOK, api.NewList(out, page.Limit, func(s Scenario) api.Cursor {
		return api.Cursor{CreatedAt: s.CreatedAt, ID: s.ID}
	}))
	return nil
}

func (h *Handler) get(w http.ResponseWriter, r *http.Request) error {
	id, err := api.PathUUID(r, "id")
	if err != nil {
		return err
	}
	q := api.NewQuery(r)
	q.AllowOnly("strategy")
	for _, name := range []string{"limit", "cursor"} {
		q.Check(!r.URL.Query().Has(name), name, "this endpoint is not paginated")
	}
	strategy := q.Enum("strategy", Strategies)
	if err := q.Err(); err != nil {
		return err
	}
	ctx := r.Context()
	if strategy == nil {
		s, err := Get(ctx, h.pool, id)
		if err != nil {
			return err
		}
		api.WriteJSON(w, http.StatusOK, s)
		return nil
	}

	var s Scenario
	var res savedResult
	err = pgx.BeginFunc(ctx, h.pool, func(tx pgx.Tx) error { // one view of both reads
		var err error
		if s, err = Get(ctx, tx, id); err != nil {
			return err
		}
		res, err = latestResult(ctx, tx, id, *strategy)
		return err
	})
	if err != nil {
		return err
	}
	if res.ID == "" {
		return api.NotFound("result_not_found", "no result is saved for this scenario and strategy; POST /scenarios/{id}/analyze first")
	}
	head, err := json.Marshal(s)
	if err != nil {
		return err
	}
	writeSpliced(w, http.StatusOK, head, "result", res.envelope())
	return nil
}

// ---- results -----------------------------------------------------------------------

type savedResult struct {
	ID            string
	Strategy      string
	EngineVersion string
	Hash          string
	CompletedAt   time.Time
	Bytes         []byte
}

// latestResult returns the newest saved result of a strategy, or a zero savedResult if there is none.
func latestResult(ctx context.Context, q db.DBTX, scenarioID, strategy string) (savedResult, error) {
	var r savedResult
	err := q.QueryRow(ctx, `SELECT id, strategy, engine_version, result_hash, completed_at, result_bytes
		FROM scenario_results WHERE scenario_id = $1 AND strategy = $2 AND run_id IS NULL ORDER BY completed_at DESC, id DESC LIMIT 1`,
		scenarioID, strategy).Scan(&r.ID, &r.Strategy, &r.EngineVersion, &r.Hash, &r.CompletedAt, &r.Bytes)
	if errors.Is(err, pgx.ErrNoRows) {
		return savedResult{}, nil
	}
	r.CompletedAt = r.CompletedAt.UTC()
	return r, err
}

// resultHead is the part of a result's JSON that names it; the simulation itself follows as "simulation".
type resultHead struct {
	ResultID      string    `json:"result_id"`
	Strategy      string    `json:"strategy"`
	ResultHash    string    `json:"result_hash"`
	EngineVersion string    `json:"engine_version"`
	CompletedAt   time.Time `json:"completed_at"`
}

// envelope is the saved result as one JSON object: its names, and the simulator's answer byte for byte.
func (r savedResult) envelope() []byte {
	head, _ := json.Marshal(resultHead{r.ID, r.Strategy, r.Hash, r.EngineVersion, r.CompletedAt})
	return spliceRaw(head, "simulation", r.Bytes)
}

// spliceRaw adds key: raw to the JSON object head, without re-encoding raw (json.Marshal would compact it and
// escape <, > and &, so the bytes would no longer match their hash).
func spliceRaw(head []byte, key string, raw []byte) []byte {
	out := make([]byte, 0, len(head)+len(key)+len(raw)+8)
	out = append(out, head[:len(head)-1]...)
	out = append(out, `,"`+key+`":`...)
	out = append(out, raw...)
	return append(out, '}')
}

func writeSpliced(w http.ResponseWriter, status int, head []byte, key string, raw []byte) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(spliceRaw(head, key, raw))
	_, _ = w.Write([]byte("\n"))
}

// ---- running the simulator ---------------------------------------------------------

type runInput struct {
	Seed         int64
	HorizonSlots int
	SlotMinutes  int
	Disruptions  []Disruption
	ConfigHash   string // as PostgreSQL computes it (scenario_config_sha256)
	Locked       bool
	Snapshot     []byte
}

func (h *Handler) loadForRun(ctx context.Context, id string) (runInput, error) {
	var in runInput
	var config []byte
	err := h.pool.QueryRow(ctx, `SELECT s.seed, s.horizon_slots, s.slot_minutes, s.disruption_config,
			scenario_config_sha256(s.disruption_config),
			EXISTS (SELECT 1 FROM scenario_results r WHERE r.scenario_id = s.id), sn.content
		FROM scenarios s JOIN snapshots sn ON sn.id = s.base_snapshot_id WHERE s.id = $1`, id).
		Scan(&in.Seed, &in.HorizonSlots, &in.SlotMinutes, &config, &in.ConfigHash, &in.Locked, &in.Snapshot)
	if errors.Is(err, pgx.ErrNoRows) {
		return runInput{}, notFound()
	}
	if err != nil {
		return runInput{}, err
	}
	var c struct {
		Disruptions []Disruption `json:"disruptions"`
	}
	if err := json.Unmarshal(config, &c); err != nil {
		return runInput{}, fmt.Errorf("scenario %s: stored disruption_config is not valid: %w", id, err)
	}
	in.Disruptions = c.Disruptions
	return in, nil
}

// simRequest is what the Python service takes. Snapshot is the stored bytes, unchanged.
type simRequest struct {
	Snapshot     json.RawMessage `json:"snapshot"`
	Strategy     string          `json:"strategy,omitempty"` // not sent to /v1/validate
	Seed         int64           `json:"seed"`
	HorizonSlots int             `json:"horizon_slots"`
	SlotMinutes  int             `json:"slot_minutes"`
	Disruptions  []Disruption    `json:"disruptions"`
}

func (in runInput) request(strategy string, disruptions []Disruption) simRequest {
	if disruptions == nil {
		disruptions = []Disruption{}
	}
	return simRequest{Snapshot: in.Snapshot, Strategy: strategy, Seed: in.Seed, HorizonSlots: in.HorizonSlots,
		SlotMinutes: in.SlotMinutes, Disruptions: disruptions}
}

// ---- POST /scenarios/{id}/disruptions ----------------------------------------------

func (h *Handler) addDisruption(w http.ResponseWriter, r *http.Request) error {
	id, err := api.PathUUID(r, "id")
	if err != nil {
		return err
	}
	var req disruptionRequest
	if err := api.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	d, err := normalize(req)
	if err != nil {
		return err
	}
	release, err := h.acquire()
	if err != nil {
		return err
	}
	defer release()
	ctx := r.Context()

	in, err := h.loadForRun(ctx, id)
	if err != nil {
		return err
	}
	if in.Locked {
		return configLocked()
	}
	if len(in.Disruptions) >= MaxDisruptions {
		return tooManyDisruptions()
	}
	proposed := append(append([]Disruption{}, in.Disruptions...), d)
	// The simulator checks the disruption against the snapshot, exactly as an analysis would, so a scenario
	// that could never be analyzed is refused now. Nothing is simulated and nothing is stored.
	if _, err := h.client.PostScenario(ctx, "/v1/validate", in.request("", proposed)); err != nil {
		return err
	}
	config, err := json.Marshal(map[string]any{"disruptions": proposed})
	if err != nil {
		return err
	}
	err = pgx.BeginFunc(ctx, h.pool, func(tx pgx.Tx) error {
		var hash string
		var locked bool
		err := tx.QueryRow(ctx, `SELECT scenario_config_sha256(disruption_config),
				EXISTS (SELECT 1 FROM scenario_results r WHERE r.scenario_id = scenarios.id)
			FROM scenarios WHERE id = $1 FOR UPDATE`, id).Scan(&hash, &locked)
		if err != nil {
			return err
		}
		if locked {
			return configLocked()
		}
		if hash != in.ConfigHash { // another disruption was added while the simulator was checking this one
			return configChanged()
		}
		if _, err := tx.Exec(ctx, `UPDATE scenarios SET disruption_config = $2 WHERE id = $1`, id, config); err != nil {
			return err
		}
		return audit.Record(ctx, tx, audit.Event{Actor: audit.ActorUnauthenticated, Action: "SCENARIO_DISRUPTION_ADDED",
			EntityType: "scenario", EntityID: id, Before: map[string]any{"disruptions": len(in.Disruptions)},
			After: map[string]any{"disruptions": len(proposed), "added": d}})
	})
	if err != nil {
		return mapGuardError(err)
	}
	s, err := Get(ctx, h.pool, id)
	if err != nil {
		return err
	}
	api.WriteJSON(w, http.StatusCreated, s)
	return nil
}

// ---- POST /scenarios/{id}/analyze --------------------------------------------------

type analyzeRequest struct {
	Strategy string          `json:"strategy"`
	Recovery *recoveryConfig `json:"recovery"` // CP_SAT only (alias of optimize)
	Settings *settings       `json:"settings"` // CP_SAT only
}

// simulationHead is the part of the simulator's answer that is checked and summarised; the rest is stored as is.
type simulationHead struct {
	EngineVersion string `json:"engine_version"`
	Strategy      string `json:"strategy"`
	Seed          int64  `json:"seed"`
	Baseline      struct {
		Metrics json.RawMessage `json:"metrics"`
	} `json:"baseline"`
	Disrupted struct {
		Metrics json.RawMessage `json:"metrics"`
	} `json:"disrupted"`
	Affected struct {
		Summary json.RawMessage `json:"summary"`
	} `json:"affected"`
}

// Replay says what a repeated analysis found.
type Replay struct {
	Matches        bool   `json:"matches"`
	PreviousID     string `json:"previous_result_id"`
	PreviousHash   string `json:"previous_result_hash"`
	AddedResultRow bool   `json:"added_result_row"`
}

type analyzeHead struct {
	ScenarioID string `json:"scenario_id"`
	Saved      bool   `json:"saved"` // a new result row was written
	resultHead
	Replay *Replay `json:"replay"`
}

func (h *Handler) analyze(w http.ResponseWriter, r *http.Request) error {
	id, err := api.PathUUID(r, "id")
	if err != nil {
		return err
	}
	var req analyzeRequest
	if err := api.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	strategy := strings.ToUpper(strings.TrimSpace(req.Strategy))
	switch strategy {
	case "CP_SAT":
		return h.optimizeFromAnalyze(w, r, id, req)
	case "FIFO", "PRIORITY", "FEASIBLE_FIRST":
		if req.Recovery != nil || req.Settings != nil {
			return api.Validation([]api.FieldError{{Field: "recovery", Message: "recovery and settings are only accepted with strategy CP_SAT"}})
		}
	default:
		return api.Validation([]api.FieldError{{Field: "strategy", Message: "must be one of FIFO, PRIORITY, FEASIBLE_FIRST, CP_SAT"}})
	}

	release, err := h.acquire()
	if err != nil {
		return err
	}
	defer release()
	ctx := r.Context()

	in, err := h.loadForRun(ctx, id)
	if err != nil {
		return err
	}
	out, err := h.client.PostScenario(ctx, "/v1/simulate", in.request(strategy, in.Disruptions))
	if err != nil {
		return err
	}
	var sim simulationHead
	if err := json.Unmarshal(out, &sim); err != nil || sim.EngineVersion == "" || sim.Strategy != strategy ||
		sim.Seed != in.Seed || sim.Baseline.Metrics == nil || sim.Disrupted.Metrics == nil || sim.Affected.Summary == nil {
		ref := api.NewRef()
		h.logger.Error("simulator answer is not a simulation of this request", "ref", ref, "scenario_id", id, "error", err)
		return api.NewError(http.StatusBadGateway, "analysis_error",
			fmt.Sprintf("the analysis service gave an unusable answer (ref %s); see server logs", ref)).
			WithDetails(map[string]any{"ref": ref})
	}
	metrics, err := json.Marshal(map[string]json.RawMessage{
		"baseline": sim.Baseline.Metrics, "disrupted": sim.Disrupted.Metrics, "affected": sim.Affected.Summary})
	if err != nil {
		return err
	}
	hash := sha256Hex(out)

	head := analyzeHead{ScenarioID: id, resultHead: resultHead{Strategy: strategy, ResultHash: hash, EngineVersion: sim.EngineVersion}}
	status := http.StatusCreated
	err = pgx.BeginFunc(ctx, h.pool, func(tx pgx.Tx) error {
		head.Saved, head.Replay, status = false, nil, http.StatusCreated
		// One analysis of a scenario and strategy at a time: two first analyses cannot both save a row.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('scenario-result:' || $1::text, 0))`,
			id+":"+strategy); err != nil {
			return err
		}
		prev, err := latestResult(ctx, tx, id, strategy)
		if err != nil {
			return err
		}
		if prev.ID != "" && prev.Hash == hash {
			// The same answer again: nothing new to store, one audit event to say it was checked.
			head.ResultID, head.CompletedAt = prev.ID, prev.CompletedAt
			head.Replay = &Replay{Matches: true, PreviousID: prev.ID, PreviousHash: prev.Hash}
			status = http.StatusOK
			return audit.Record(ctx, tx, audit.Event{Actor: audit.ActorUnauthenticated, Action: "SCENARIO_REPLAYED",
				EntityType: "scenario", EntityID: id, After: map[string]any{
					"strategy": strategy, "result_id": prev.ID, "result_hash": hash, "matches": true}})
		}
		var resultID string
		var completedAt time.Time
		if err := tx.QueryRow(ctx, `INSERT INTO scenario_results
				(scenario_id, strategy, metrics_json, engine_version, result_bytes, result_hash, config_sha256)
			VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING id, completed_at`,
			id, strategy, metrics, sim.EngineVersion, []byte(out), hash, in.ConfigHash).Scan(&resultID, &completedAt); err != nil {
			return err
		}
		head.Saved, head.ResultID, head.CompletedAt = true, resultID, completedAt.UTC()
		action := "SCENARIO_ANALYZED"
		after := map[string]any{"strategy": strategy, "result_id": resultID, "result_hash": hash, "engine_version": sim.EngineVersion}
		if prev.ID != "" {
			// A replay that gave a different answer: reported, and kept next to the first, never over it.
			status = http.StatusOK
			head.Replay = &Replay{Matches: false, PreviousID: prev.ID, PreviousHash: prev.Hash, AddedResultRow: true}
			action = "SCENARIO_REPLAY_MISMATCH"
			after["previous_result_id"], after["previous_result_hash"] = prev.ID, prev.Hash
		}
		return audit.Record(ctx, tx, audit.Event{Actor: audit.ActorUnauthenticated, Action: action,
			EntityType: "scenario", EntityID: id, After: after})
	})
	if err != nil {
		return mapGuardError(err)
	}
	b, err := json.Marshal(head)
	if err != nil {
		return err
	}
	writeSpliced(w, status, b, "simulation", out)
	return nil
}
