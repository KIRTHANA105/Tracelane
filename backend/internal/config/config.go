// Package config loads runtime settings from environment variables.
// Secrets (such as the database password inside DATABASE_URL) are never
// hardcoded in source.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	DatabaseURL string
	HTTPAddr    string
	LogLevel    slog.Level
	// MaxConcurrentRuns caps settlement batch runs in progress at once
	// (BATCH_MAX_CONCURRENT_RUNS, 1-4, default 2). Each run uses up to two of
	// the pool's 10 connections.
	MaxConcurrentRuns int
	// SettlementLockTimeout bounds one settlement attempt's wait for a row
	// lock (SETTLEMENT_LOCK_TIMEOUT, a Go duration from 100ms to 30s,
	// default 5s). A timeout is recorded as a not-settled attempt.
	SettlementLockTimeout time.Duration
	// AnalysisURL is the base URL of the Python graph analysis service
	// (ANALYSIS_URL, default http://analysis:8000, its Docker Compose name).
	AnalysisURL string
	// MaxSnapshots caps stored scenario snapshots (SCENARIO_MAX_SNAPSHOTS,
	// 1 to 100000, default 1000). At the cap POST /scenarios without
	// base_snapshot_id answers 409; nothing is ever deleted.
	MaxSnapshots int
	// MaxConcurrentSimulations caps scenario simulations in progress at once
	// (SCENARIO_MAX_CONCURRENT_SIMULATIONS, 1 to 8, default 2). More get 429.
	MaxConcurrentSimulations int
}

// Load reads configuration from the process environment.
func Load() (Config, error) {
	return LoadFrom(os.Getenv)
}

// LoadFrom reads configuration using the given lookup function (testable).
func LoadFrom(getenv func(string) string) (Config, error) {
	cfg := Config{
		DatabaseURL: strings.TrimSpace(getenv("DATABASE_URL")),
		HTTPAddr:    strings.TrimSpace(getenv("HTTP_ADDR")),
		LogLevel:    slog.LevelInfo,

		MaxConcurrentRuns:     2,
		SettlementLockTimeout: 5 * time.Second,
		AnalysisURL:           "http://analysis:8000",

		MaxSnapshots:             1000,
		MaxConcurrentSimulations: 2,
	}
	if cfg.DatabaseURL == "" {
		return Config{}, errors.New("DATABASE_URL is required")
	}
	if cfg.HTTPAddr == "" {
		cfg.HTTPAddr = ":8080"
	}
	if lvl := strings.TrimSpace(getenv("LOG_LEVEL")); lvl != "" {
		if err := cfg.LogLevel.UnmarshalText([]byte(lvl)); err != nil {
			return Config{}, fmt.Errorf("invalid LOG_LEVEL %q: %w", lvl, err)
		}
	}
	if v := strings.TrimSpace(getenv("BATCH_MAX_CONCURRENT_RUNS")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 4 {
			return Config{}, fmt.Errorf("invalid BATCH_MAX_CONCURRENT_RUNS %q: must be 1 to 4", v)
		}
		cfg.MaxConcurrentRuns = n
	}
	if v := strings.TrimSpace(getenv("SETTLEMENT_LOCK_TIMEOUT")); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < 100*time.Millisecond || d > 30*time.Second {
			return Config{}, fmt.Errorf("invalid SETTLEMENT_LOCK_TIMEOUT %q: must be a duration from 100ms to 30s", v)
		}
		cfg.SettlementLockTimeout = d
	}
	if v := strings.TrimSpace(getenv("ANALYSIS_URL")); v != "" {
		u, err := url.Parse(v)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
			return Config{}, fmt.Errorf("invalid ANALYSIS_URL %q: must be an http(s) base URL such as http://analysis:8000", v)
		}
		cfg.AnalysisURL = v
	}
	if v := strings.TrimSpace(getenv("SCENARIO_MAX_SNAPSHOTS")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 100_000 {
			return Config{}, fmt.Errorf("invalid SCENARIO_MAX_SNAPSHOTS %q: must be 1 to 100000", v)
		}
		cfg.MaxSnapshots = n
	}
	if v := strings.TrimSpace(getenv("SCENARIO_MAX_CONCURRENT_SIMULATIONS")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 8 {
			return Config{}, fmt.Errorf("invalid SCENARIO_MAX_CONCURRENT_SIMULATIONS %q: must be 1 to 8", v)
		}
		cfg.MaxConcurrentSimulations = n
	}
	return cfg, nil
}
