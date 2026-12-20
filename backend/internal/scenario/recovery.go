package scenario

// Phase 7: recovery optimization (docs/phase7-plan.md). POST /scenarios/{id}/optimize runs all four strategies
// on the scenario's snapshot in the Python service (/v1/recover) and stores the answer as four scenario_results
// rows (one per strategy) in one transaction; GET /scenarios/{id}/comparison returns the latest stored run.
// The result bytes are stored and returned exactly as the service produced them (spliced, never re-encoded).

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/clearset/backend/internal/api"
	"github.com/clearset/backend/internal/audit"
	"github.com/jackc/pgx/v5"
)

// RecoverTimeout bounds the call to /v1/recover: above the solver's 15 s wall-clock ceiling, below the API's
// 25 s request deadline.
const RecoverTimeout = 20 * time.Second

var recoveryStrategies = []string{"FIFO", "PRIORITY", "FEASIBLE_FIRST", "CP_SAT"}

type dependency struct {
	PaymentID string `json:"payment_id"`
	DependsOn string `json:"depends_on_payment_id"`
}

type requirement struct {
	PaymentID string `json:"payment_id"`
	BySlot    *int   `json:"by_slot"`
}

type recoveryConfig struct {
	Dependencies  []dependency  `json:"dependencies,omitempty"`
	Required      []requirement `json:"required,omitempty"`
	HardDeadlines bool          `json:"hard_deadlines,omitempty"`
	SlotCapacity  *int          `json:"slot_capacity,omitempty"`
}

type weights struct {
	Delay     *int `json:"delay,omitempty"`
	Lateness  *int `json:"lateness,omitempty"`
	Liquidity *int `json:"liquidity,omitempty"`
	Unsettled *int `json:"unsettled,omitempty"`
}

type settings struct {
	Weights                  *weights `json:"weights,omitempty"`
	DeterministicBudgetMilli *int     `json:"deterministic_budget_milli,omitempty"`
	MaxWallSeconds           *int     `json:"max_wall_seconds,omitempty"`
}

type optimizeRequest struct {
	Recovery *recoveryConfig `json:"recovery"`
	Settings *settings       `json:"settings"`
}

// stored is the canonical form of a request's recovery config and settings: Go's encoding of fixed structs,
// so the same config always gives the same bytes and hash (the replay key).
type stored struct {
	Recovery recoveryConfig `json:"recovery"`
	Settings settings       `json:"settings"`
}

func (r optimizeRequest) canonical() stored {
	var s stored
	if r.Recovery != nil {
		s.Recovery = *r.Recovery
	}
	if r.Settings != nil {
		s.Settings = *r.Settings
	}
	return s
}

// validate checks shapes and ranges here, so a bad request is a 400 and not a 502 from the service. The
// service checks everything again, and checks ids against the snapshot (its 422s are passed through).
func (s stored) validate(horizon int) error {
	var errs []api.FieldError
	bad := func(field, msg string) { errs = append(errs, api.FieldError{Field: field, Message: msg}) }
	id := func(field, v string) {
		if v == "" || len(v) > 64 {
			bad(field, "must be a payment id of 1 to 64 characters")
		}
	}
	rng := func(field string, v *int, lo, hi int) {
		if v != nil && (*v < lo || *v > hi) {
			bad(field, fmt.Sprintf("must be between %d and %d", lo, hi))
		}
	}
	if len(s.Recovery.Dependencies) > 200 {
		bad("recovery.dependencies", "at most 200")
	}
	for i, d := range s.Recovery.Dependencies {
		id(fmt.Sprintf("recovery.dependencies[%d].payment_id", i), d.PaymentID)
		id(fmt.Sprintf("recovery.dependencies[%d].depends_on_payment_id", i), d.DependsOn)
	}
	if len(s.Recovery.Required) > 100 {
		bad("recovery.required", "at most 100")
	}
	for i, q := range s.Recovery.Required {
		id(fmt.Sprintf("recovery.required[%d].payment_id", i), q.PaymentID)
		rng(fmt.Sprintf("recovery.required[%d].by_slot", i), q.BySlot, 0, horizon-1)
	}
	rng("recovery.slot_capacity", s.Recovery.SlotCapacity, 1, 1000)
	if w := s.Settings.Weights; w != nil {
		rng("settings.weights.delay", w.Delay, 0, 100_000)
		rng("settings.weights.lateness", w.Lateness, 0, 100_000)
		rng("settings.weights.liquidity", w.Liquidity, 0, 100_000)
		rng("settings.weights.unsettled", w.Unsettled, 0, 100_000)
	}
	rng("settings.deterministic_budget_milli", s.Settings.DeterministicBudgetMilli, 10, 2000)
	rng("settings.max_wall_seconds", s.Settings.MaxWallSeconds, 1, 15)
	if errs != nil {
		return api.Validation(errs)
	}
	return nil
}

// recoverRequest is what /v1/recover takes.
type recoverRequest struct {
	simRequest
	Recovery recoveryConfig `json:"recovery"`
	Settings settings       `json:"settings"`
}

// recoveryHead is the part of the service's answer that is checked and summarised; the rest is stored as is.
type recoveryHead struct {
	EngineVersion string `json:"engine_version"`
	Problem       struct {
		SHA256 string `json:"sha256"`
		Seed   int64  `json:"seed"`
	} `json:"problem"`
	Strategies []struct {
		Strategy        string          `json:"strategy"`
		Outcome         string          `json:"outcome"`
		RequirementsMet *bool           `json:"requirements_met"`
		Objective       json.RawMessage `json:"objective"`
		Metrics         json.RawMessage `json:"metrics"`
	} `json:"strategies"`
	Comparison json.RawMessage `json:"comparison"`
}

type optimizeHead struct {
	ScenarioID    string         `json:"scenario_id"`
	RunID         string         `json:"run_id"`
	Saved         bool           `json:"saved"`
	ResultHash    string         `json:"result_hash"`
	ProblemSHA256 string         `json:"problem_sha256"`
	EngineVersion string         `json:"engine_version"`
	CompletedAt   time.Time      `json:"completed_at"`
	RuntimeMs     map[string]int `json:"runtime_ms"` // wall clock of this call; machine-dependent, not hashed
	Replay        *Replay        `json:"replay"`
}

func (h *Handler) optimize(w http.ResponseWriter, r *http.Request) error {
	id, err := api.PathUUID(r, "id")
	if err != nil {
		return err
	}
	var req optimizeRequest
	if err := api.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	return h.runOptimize(w, r, id, req)
}

func (h *Handler) runOptimize(w http.ResponseWriter, r *http.Request, id string, req optimizeRequest) error {
	ctx := r.Context()
	cfg := req.canonical()
	var horizon int
	if err := h.pool.QueryRow(ctx, `SELECT horizon_slots FROM scenarios WHERE id = $1`, id).Scan(&horizon); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return notFound()
		}
		return err
	}
	if err := cfg.validate(horizon); err != nil {
		return err
	}
	cfgBytes, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	cfgHash := sha256Hex(cfgBytes)

	release, err := h.acquire()
	if err != nil {
		return err
	}
	defer release()
	in, err := h.loadForRun(ctx, id)
	if err != nil {
		return err
	}
	out, err := h.client.PostScenarioWithin(ctx, "/v1/recover",
		recoverRequest{simRequest: in.request("", in.Disruptions), Recovery: cfg.Recovery, Settings: cfg.Settings}, RecoverTimeout)
	if err != nil {
		return err
	}
	var env struct {
		Result json.RawMessage `json:"result"`
		Timing struct {
			WallMs map[string]int `json:"wall_ms"`
		} `json:"timing"`
	}
	var head recoveryHead
	if err := json.Unmarshal(out, &env); err == nil {
		err = json.Unmarshal(env.Result, &head)
	}
	if !head.valid(in.Seed) {
		ref := api.NewRef()
		h.logger.Error("recovery answer is not a recovery of this request", "ref", ref, "scenario_id", id)
		return api.NewError(http.StatusBadGateway, "analysis_error",
			fmt.Sprintf("the analysis service gave an unusable answer (ref %s); see server logs", ref)).
			WithDetails(map[string]any{"ref": ref})
	}
	hash := sha256Hex(env.Result)
	resp := optimizeHead{ScenarioID: id, ResultHash: hash, ProblemSHA256: head.Problem.SHA256,
		EngineVersion: head.EngineVersion, RuntimeMs: env.Timing.WallMs}
	status := http.StatusCreated
	err = pgx.BeginFunc(ctx, h.pool, func(tx pgx.Tx) error {
		resp.Saved, resp.Replay, status = false, nil, http.StatusCreated
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('scenario-recovery:' || $1::text, 0))`,
			id+":"+cfgHash); err != nil {
			return err
		}
		var prevRun, prevHash string
		var prevAt time.Time
		err := tx.QueryRow(ctx, `SELECT run_id, result_hash, completed_at FROM scenario_results
			WHERE scenario_id = $1 AND recovery_config_sha256 = $2 ORDER BY completed_at DESC, id DESC LIMIT 1`,
			id, cfgHash).Scan(&prevRun, &prevHash, &prevAt)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if prevRun != "" && prevHash == hash {
			resp.RunID, resp.CompletedAt = prevRun, prevAt.UTC()
			resp.Replay = &Replay{Matches: true, PreviousID: prevRun, PreviousHash: prevHash}
			status = http.StatusOK
			return audit.Record(ctx, tx, audit.Event{Actor: audit.ActorUnauthenticated, Action: "SCENARIO_RECOVERY_REPLAYED",
				EntityType: "scenario", EntityID: id, After: map[string]any{"run_id": prevRun, "result_hash": hash, "matches": true}})
		}
		if err := tx.QueryRow(ctx, `SELECT gen_random_uuid()::text, now()`).Scan(&resp.RunID, &resp.CompletedAt); err != nil {
			return err
		}
		resp.CompletedAt = resp.CompletedAt.UTC()
		for _, s := range head.Strategies {
			metrics, err := json.Marshal(map[string]any{"outcome": s.Outcome, "requirements_met": s.RequirementsMet,
				"objective": s.Objective, "metrics": s.Metrics})
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO scenario_results (scenario_id, strategy, metrics_json, engine_version,
					result_bytes, result_hash, config_sha256, run_id, problem_sha256, recovery_config, recovery_config_sha256,
					outcome, runtime_ms, completed_at)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)`,
				id, s.Strategy, metrics, head.EngineVersion, []byte(env.Result), hash, in.ConfigHash, resp.RunID,
				head.Problem.SHA256, cfgBytes, cfgHash, s.Outcome, max(0, env.Timing.WallMs[s.Strategy]), resp.CompletedAt); err != nil {
				return err
			}
		}
		resp.Saved = true
		action, after := "SCENARIO_OPTIMIZED", map[string]any{"run_id": resp.RunID, "result_hash": hash,
			"problem_sha256": head.Problem.SHA256, "engine_version": head.EngineVersion}
		if prevRun != "" {
			status, action = http.StatusOK, "SCENARIO_RECOVERY_REPLAY_MISMATCH"
			resp.Replay = &Replay{Matches: false, PreviousID: prevRun, PreviousHash: prevHash, AddedResultRow: true}
			after["previous_run_id"], after["previous_result_hash"] = prevRun, prevHash
		}
		return audit.Record(ctx, tx, audit.Event{Actor: audit.ActorUnauthenticated, Action: action,
			EntityType: "scenario", EntityID: id, After: after})
	})
	if err != nil {
		return mapGuardError(err)
	}
	b, err := json.Marshal(resp)
	if err != nil {
		return err
	}
	writeSpliced(w, status, b, "recovery", env.Result)
	return nil
}

func (h recoveryHead) valid(seed int64) bool {
	if h.EngineVersion == "" || len(h.Problem.SHA256) != 64 || h.Problem.Seed != seed || len(h.Comparison) == 0 ||
		len(h.Strategies) != len(recoveryStrategies) {
		return false
	}
	for i, s := range h.Strategies {
		if s.Strategy != recoveryStrategies[i] || s.Outcome == "" {
			return false
		}
	}
	return true
}

// ---- GET /scenarios/{id}/comparison -----------------------------------------------------

type comparisonHead struct {
	ScenarioID     string          `json:"scenario_id"`
	RunID          string          `json:"run_id"`
	ResultHash     string          `json:"result_hash"`
	ProblemSHA256  string          `json:"problem_sha256"`
	EngineVersion  string          `json:"engine_version"`
	CompletedAt    time.Time       `json:"completed_at"`
	RecoveryConfig json.RawMessage `json:"recovery_config"`
	RuntimeMs      map[string]int  `json:"runtime_ms"`
}

func (h *Handler) comparison(w http.ResponseWriter, r *http.Request) error {
	id, err := api.PathUUID(r, "id")
	if err != nil {
		return err
	}
	q := api.NewQuery(r)
	q.AllowOnly()
	if err := q.Err(); err != nil {
		return err
	}
	ctx := r.Context()
	head := comparisonHead{ScenarioID: id, RuntimeMs: map[string]int{}}
	var raw []byte
	err = pgx.BeginFunc(ctx, h.pool, func(tx pgx.Tx) error {
		if _, err := Get(ctx, tx, id); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT run_id, strategy, result_hash, problem_sha256, engine_version, completed_at,
				recovery_config, runtime_ms, result_bytes
			FROM scenario_results WHERE run_id = (SELECT run_id FROM scenario_results
				WHERE scenario_id = $1 AND run_id IS NOT NULL ORDER BY completed_at DESC, id DESC LIMIT 1)`, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		var seen []string
		for rows.Next() {
			var strategy, hash string
			var cfg, bytes []byte
			var ms int
			if err := rows.Scan(&head.RunID, &strategy, &hash, &head.ProblemSHA256, &head.EngineVersion, &head.CompletedAt,
				&cfg, &ms, &bytes); err != nil {
				return err
			}
			if head.ResultHash != "" && hash != head.ResultHash || sha256Hex(bytes) != hash {
				return fmt.Errorf("scenario %s run %s: rows disagree on the result", id, head.RunID)
			}
			head.ResultHash, head.RecoveryConfig, raw = hash, cfg, bytes
			head.RuntimeMs[strategy] = ms
			seen = append(seen, strategy)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		slices.Sort(seen)
		if len(seen) > 0 && !slices.Equal(seen, []string{"CP_SAT", "FEASIBLE_FIRST", "FIFO", "PRIORITY"}) {
			return fmt.Errorf("scenario %s run %s: strategies %v", id, head.RunID, seen)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if head.RunID == "" {
		return api.NotFound("result_not_found", "no recovery comparison is saved for this scenario; POST /scenarios/{id}/optimize first")
	}
	head.CompletedAt = head.CompletedAt.UTC()
	b, err := json.Marshal(head)
	if err != nil {
		return err
	}
	writeSpliced(w, http.StatusOK, b, "recovery", raw)
	return nil
}

// optimizeFromAnalyze serves POST /analyze with strategy CP_SAT (an alias of optimize).
func (h *Handler) optimizeFromAnalyze(w http.ResponseWriter, r *http.Request, id string, req analyzeRequest) error {
	return h.runOptimize(w, r, id, optimizeRequest{Recovery: req.Recovery, Settings: req.Settings})
}
