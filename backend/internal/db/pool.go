// Package db owns PostgreSQL access: the connection pool, migrations and the
// database readiness checks. PostgreSQL is the source of truth.
package db

import (
	"context"
	"errors"
	"fmt"

	"github.com/clearset/backend/internal/health"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// NewPool creates a pgx connection pool. Connections are opened lazily, so the
// API process can start (and report "not ready") while the database is down.
func NewPool(ctx context.Context, databaseURL string) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("parse DATABASE_URL: %w", err)
	}
	cfg.MaxConns = 10
	return pgxpool.NewWithConfig(ctx, cfg)
}

// PingCheck reports whether the database answers a round trip.
func PingCheck(pool *pgxpool.Pool) health.Check {
	return health.Check{
		Name: "database",
		Run: func(ctx context.Context) error {
			return pool.Ping(ctx)
		},
	}
}

// SchemaCheck reports whether migrations are fully applied (expected version,
// not dirty). A dirty version means a migration failed half-way.
func SchemaCheck(pool *pgxpool.Pool, expected uint) health.Check {
	return health.Check{
		Name: "migrations",
		Run: func(ctx context.Context) error {
			var version int64
			var dirty bool
			err := pool.QueryRow(ctx, `SELECT version, dirty FROM schema_migrations LIMIT 1`).Scan(&version, &dirty)
			if err != nil {
				var pgErr *pgconn.PgError
				if errors.Is(err, pgx.ErrNoRows) || (errors.As(err, &pgErr) && pgErr.Code == "42P01") {
					return health.Public("no migrations applied") // 42P01: table does not exist
				}
				return err
			}
			if dirty {
				return health.Public(fmt.Sprintf("migration %d is dirty (failed part-way)", version))
			}
			if uint(version) != expected {
				return health.Public(fmt.Sprintf("schema at version %d, expected %d", version, expected))
			}
			return nil
		},
	}
}
