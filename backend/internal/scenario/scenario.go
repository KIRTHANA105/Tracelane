// Package scenario implements Phase 6: disruption scenarios on a stored snapshot of the simulated network.
//
// A scenario never touches baseline data. It reads one consistent snapshot (stored byte for byte, with its
// SHA-256), sends it with the disruptions to the Python simulator, and saves the answer. Snapshots,
// scenarios (after their first analysis) and results are append-only, enforced by PostgreSQL triggers;
// there is no delete or purge endpoint. See docs/phase6-plan.md and docs/phase6-summary.md.
package scenario

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/clearset/backend/internal/api"
	"github.com/clearset/backend/internal/db"
	"github.com/jackc/pgx/v5"
)

const (
	// Disclaimer is on every scenario the API returns.
	Disclaimer = "Simulated scenario on a stored snapshot. Baseline data is never changed; results describe this " +
		"snapshot, strategy, seed and set of disruptions only."

	// snapshotLockKey serialises the "count, then insert" of snapshot creation, so concurrent requests
	// cannot pass the cap together. Held until the transaction ends.
	snapshotLockKey int64 = 0x436C53_5363_6E31 // "ClSScn1"

	retryAfterSeconds = 5
)

// Limits are the caps of this phase. Zero values take the defaults.
type Limits struct {
	MaxBanks         int // banks in one snapshot
	MaxPayments      int // payments in one snapshot
	MaxSnapshotBytes int // size of one stored snapshot
	MaxSnapshots     int // stored snapshots; at the cap new ones are refused, never old ones deleted
	MaxConcurrent    int // simulations in progress at once; more get 429
}

func DefaultLimits() Limits {
	return Limits{MaxBanks: 1_000, MaxPayments: 5_000, MaxSnapshotBytes: 4 << 20, MaxSnapshots: 1_000, MaxConcurrent: 2}
}

func (l Limits) withDefaults() Limits {
	d := DefaultLimits()
	if l.MaxBanks <= 0 {
		l.MaxBanks = d.MaxBanks
	}
	if l.MaxPayments <= 0 {
		l.MaxPayments = d.MaxPayments
	}
	if l.MaxSnapshotBytes <= 0 {
		l.MaxSnapshotBytes = d.MaxSnapshotBytes
	}
	if l.MaxSnapshots <= 0 {
		l.MaxSnapshots = d.MaxSnapshots
	}
	if l.MaxConcurrent <= 0 {
		l.MaxConcurrent = d.MaxConcurrent
	}
	return l
}

// Strategies a simulation (analyze) can use. CP_SAT is a planning strategy: analyze with CP_SAT is an alias of
// POST /scenarios/{id}/optimize, and its results are read with GET /scenarios/{id}/comparison.
var Strategies = []string{"FIFO", "PRIORITY", "FEASIBLE_FIRST"}

// SnapshotInfo describes a stored snapshot. The bytes themselves are never returned.
type SnapshotInfo struct {
	ID           string    `json:"id"`
	AsOf         time.Time `json:"as_of"`
	BankCount    int       `json:"bank_count"`
	PaymentCount int       `json:"payment_count"`
	SizeBytes    int       `json:"size_bytes"`
	SHA256       string    `json:"sha256"`
	CreatedAt    time.Time `json:"created_at"`
}

// ResultSummary is one saved result, without its (large) content.
type ResultSummary struct {
	ID            string          `json:"id"`
	Strategy      string          `json:"strategy"`
	EngineVersion string          `json:"engine_version"`
	ResultHash    string          `json:"result_hash"`
	CompletedAt   time.Time       `json:"completed_at"`
	Metrics       json.RawMessage `json:"metrics"`
}

// Scenario is a scenario as the API returns it.
type Scenario struct {
	ID           string          `json:"id"`
	Name         string          `json:"name"`
	Seed         int64           `json:"seed"`
	HorizonSlots int             `json:"horizon_slots"`
	SlotMinutes  int             `json:"slot_minutes"`
	Snapshot     SnapshotInfo    `json:"snapshot"`
	Disruptions  []Disruption    `json:"disruptions"`
	ConfigLocked bool            `json:"config_locked"` // true once a result is saved: no more disruptions
	ResultsCount int             `json:"results_count"`
	Results      []ResultSummary `json:"results,omitempty"` // GET /scenarios/{id} only
	Disclaimer   string          `json:"disclaimer"`
	CreatedAt    time.Time       `json:"created_at"`
}

const scenarioColumns = `s.id, s.name, s.seed, s.horizon_slots, s.slot_minutes, s.disruption_config, s.created_at,
	sn.id, sn.as_of, sn.bank_count, sn.payment_count, octet_length(sn.content), sn.content_sha256, sn.created_at,
	(SELECT count(*) FROM scenario_results r WHERE r.scenario_id = s.id)`

const scenarioFrom = ` FROM scenarios s JOIN snapshots sn ON sn.id = s.base_snapshot_id`

func scanScenario(row pgx.Row) (Scenario, error) {
	var s Scenario
	var config []byte
	err := row.Scan(&s.ID, &s.Name, &s.Seed, &s.HorizonSlots, &s.SlotMinutes, &config, &s.CreatedAt,
		&s.Snapshot.ID, &s.Snapshot.AsOf, &s.Snapshot.BankCount, &s.Snapshot.PaymentCount, &s.Snapshot.SizeBytes,
		&s.Snapshot.SHA256, &s.Snapshot.CreatedAt, &s.ResultsCount)
	if err != nil {
		return Scenario{}, err
	}
	var c struct {
		Disruptions []Disruption `json:"disruptions"`
	}
	if err := json.Unmarshal(config, &c); err != nil {
		return Scenario{}, fmt.Errorf("scenario %s: stored disruption_config is not valid: %w", s.ID, err)
	}
	s.Disruptions = c.Disruptions
	if s.Disruptions == nil {
		s.Disruptions = []Disruption{}
	}
	s.ConfigLocked = s.ResultsCount > 0
	s.Disclaimer = Disclaimer
	s.AsUTC()
	return s, nil
}

// AsUTC makes every timestamp UTC, as the rest of the API prints them.
func (s *Scenario) AsUTC() {
	s.CreatedAt = s.CreatedAt.UTC()
	s.Snapshot.AsOf = s.Snapshot.AsOf.UTC()
	s.Snapshot.CreatedAt = s.Snapshot.CreatedAt.UTC()
}

func notFound() error { return api.NotFound("scenario_not_found", "scenario not found") }

// Get returns one scenario with its saved results (summaries).
func Get(ctx context.Context, q db.DBTX, id string) (Scenario, error) {
	s, err := scanScenario(q.QueryRow(ctx, `SELECT `+scenarioColumns+scenarioFrom+` WHERE s.id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Scenario{}, notFound()
	}
	if err != nil {
		return Scenario{}, err
	}
	rows, err := q.Query(ctx, `SELECT id, strategy, engine_version, result_hash, completed_at, metrics_json
		FROM scenario_results WHERE scenario_id = $1 ORDER BY completed_at DESC, id DESC`, id)
	if err != nil {
		return Scenario{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var r ResultSummary
		if err := rows.Scan(&r.ID, &r.Strategy, &r.EngineVersion, &r.ResultHash, &r.CompletedAt, &r.Metrics); err != nil {
			return Scenario{}, err
		}
		r.CompletedAt = r.CompletedAt.UTC()
		s.Results = append(s.Results, r)
	}
	return s, rows.Err()
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// ---- errors ------------------------------------------------------------------------

func snapshotLimitReached(limit, stored int) error {
	return api.NewError(http.StatusConflict, "snapshot_limit_reached",
		fmt.Sprintf("the limit of %d stored snapshots is reached. Snapshots are never deleted, so no new one can be taken. "+
			"Create the scenario on a stored snapshot with base_snapshot_id, or raise SCENARIO_MAX_SNAPSHOTS", limit)).
		WithDetails(map[string]any{"limit": limit, "stored": stored})
}

func configLocked() error {
	return api.NewError(http.StatusConflict, "scenario_locked",
		"the disruptions of a scenario cannot change after its first analysis was saved. "+
			"Create a new scenario on the same snapshot with base_snapshot_id")
}

func configChanged() error {
	return api.NewError(http.StatusConflict, "scenario_config_changed",
		"the scenario's disruptions changed while this request was running; nothing was saved. Retry")
}

// mapGuardError turns the two errors that the scenario triggers raise (migration 000012) into 409s.
func mapGuardError(err error) error {
	if _, constraint, ok := api.PgConstraint(err); ok {
		switch constraint {
		case "scenario_config_locked":
			return configLocked()
		case "scenario_result_config_changed":
			return configChanged()
		}
	}
	return err
}
