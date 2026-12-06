// Package audit writes and reads the append-only audit trail. Events are
// always written with the caller's transaction, so an audited change and its
// audit row commit or roll back together.
package audit

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/clearset/backend/internal/db"
)

// ActorUnauthenticated is recorded until authentication exists (later phase).
const ActorUnauthenticated = "unauthenticated"

// Event is one audited action. Before and After are marshalled to JSON; nil means NULL.
type Event struct {
	Actor      string
	Action     string
	EntityType string
	EntityID   string
	Before     any
	After      any
}

// Entry is a stored audit event.
type Entry struct {
	Seq        int64           `json:"seq"`
	Actor      string          `json:"actor"`
	Action     string          `json:"action"`
	EntityType string          `json:"entity_type"`
	EntityID   string          `json:"entity_id"`
	Before     json.RawMessage `json:"before"`
	After      json.RawMessage `json:"after"`
	CreatedAt  time.Time       `json:"created_at"`
}

// Record inserts e using q (normally the caller's transaction).
func Record(ctx context.Context, q db.DBTX, e Event) error {
	before, err := toJSON(e.Before)
	if err != nil {
		return err
	}
	after, err := toJSON(e.After)
	if err != nil {
		return err
	}
	_, err = q.Exec(ctx, `INSERT INTO audit_events (actor, action, entity_type, entity_id, before_json, after_json)
		VALUES ($1, $2, $3, $4, $5, $6)`, e.Actor, e.Action, e.EntityType, e.EntityID, before, after)
	if err != nil {
		return fmt.Errorf("record audit %s %s: %w", e.EntityType, e.Action, err)
	}
	return nil
}

// ListForEntity returns every event for one entity, oldest first (by seq).
func ListForEntity(ctx context.Context, q db.DBTX, entityType, entityID string) ([]Entry, error) {
	rows, err := q.Query(ctx, `SELECT seq, actor, action, entity_type, entity_id, before_json, after_json, created_at
		FROM audit_events WHERE entity_type = $1 AND entity_id = $2 ORDER BY seq`, entityType, entityID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Entry{}
	for rows.Next() {
		var e Entry
		var before, after []byte
		if err := rows.Scan(&e.Seq, &e.Actor, &e.Action, &e.EntityType, &e.EntityID, &before, &after, &e.CreatedAt); err != nil {
			return nil, err
		}
		e.Before, e.After = rawOrNull(before), rawOrNull(after)
		out = append(out, e)
	}
	return out, rows.Err()
}

func toJSON(v any) ([]byte, error) {
	if v == nil {
		return nil, nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("marshal audit state: %w", err)
	}
	return b, nil
}

func rawOrNull(b []byte) json.RawMessage {
	if b == nil {
		return json.RawMessage("null")
	}
	return b
}
