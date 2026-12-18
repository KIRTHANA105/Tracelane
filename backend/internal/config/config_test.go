package config

import (
	"log/slog"
	"testing"
	"time"
)

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestLoadRequiresDatabaseURL(t *testing.T) {
	if _, err := LoadFrom(env(nil)); err == nil {
		t.Fatal("expected error when DATABASE_URL is missing")
	}
}

func TestLoadDefaults(t *testing.T) {
	cfg, err := LoadFrom(env(map[string]string{"DATABASE_URL": "postgres://x"}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.HTTPAddr != ":8080" {
		t.Errorf("HTTPAddr = %q, want :8080", cfg.HTTPAddr)
	}
	if cfg.LogLevel != slog.LevelInfo {
		t.Errorf("LogLevel = %v, want INFO", cfg.LogLevel)
	}
}

func TestLoadRejectsBadLogLevel(t *testing.T) {
	_, err := LoadFrom(env(map[string]string{"DATABASE_URL": "postgres://x", "LOG_LEVEL": "loud"}))
	if err == nil {
		t.Fatal("expected error for invalid LOG_LEVEL")
	}
}

func TestMaxConcurrentRuns(t *testing.T) {
	cfg, err := LoadFrom(env(map[string]string{"DATABASE_URL": "postgres://x"}))
	if err != nil || cfg.MaxConcurrentRuns != 2 {
		t.Fatalf("default = %d (err %v), want 2", cfg.MaxConcurrentRuns, err)
	}
	cfg, err = LoadFrom(env(map[string]string{"DATABASE_URL": "postgres://x", "BATCH_MAX_CONCURRENT_RUNS": "3"}))
	if err != nil || cfg.MaxConcurrentRuns != 3 {
		t.Fatalf("3 -> %d (err %v)", cfg.MaxConcurrentRuns, err)
	}
	for _, bad := range []string{"0", "5", "two", "-1"} {
		if _, err := LoadFrom(env(map[string]string{"DATABASE_URL": "postgres://x", "BATCH_MAX_CONCURRENT_RUNS": bad})); err == nil {
			t.Errorf("BATCH_MAX_CONCURRENT_RUNS=%q accepted", bad)
		}
	}
}

func TestSettlementLockTimeout(t *testing.T) {
	cfg, err := LoadFrom(env(map[string]string{"DATABASE_URL": "postgres://x"}))
	if err != nil || cfg.SettlementLockTimeout != 5*time.Second {
		t.Fatalf("default = %v (err %v), want 5s", cfg.SettlementLockTimeout, err)
	}
	cfg, err = LoadFrom(env(map[string]string{"DATABASE_URL": "postgres://x", "SETTLEMENT_LOCK_TIMEOUT": "300ms"}))
	if err != nil || cfg.SettlementLockTimeout != 300*time.Millisecond {
		t.Fatalf("300ms -> %v (err %v)", cfg.SettlementLockTimeout, err)
	}
	for _, bad := range []string{"5", "50ms", "31s", "-1s", "soon"} {
		if _, err := LoadFrom(env(map[string]string{"DATABASE_URL": "postgres://x", "SETTLEMENT_LOCK_TIMEOUT": bad})); err == nil {
			t.Errorf("SETTLEMENT_LOCK_TIMEOUT=%q accepted", bad)
		}
	}
}

func TestAnalysisURL(t *testing.T) {
	cfg, err := LoadFrom(env(map[string]string{"DATABASE_URL": "postgres://x"}))
	if err != nil || cfg.AnalysisURL != "http://analysis:8000" {
		t.Fatalf("default = %q (err %v)", cfg.AnalysisURL, err)
	}
	cfg, err = LoadFrom(env(map[string]string{"DATABASE_URL": "postgres://x", "ANALYSIS_URL": "http://localhost:8001"}))
	if err != nil || cfg.AnalysisURL != "http://localhost:8001" {
		t.Fatalf("override = %q (err %v)", cfg.AnalysisURL, err)
	}
	for _, bad := range []string{"analysis:8000", "ftp://analysis", "http://", "http://a?x=1", "://"} {
		if _, err := LoadFrom(env(map[string]string{"DATABASE_URL": "postgres://x", "ANALYSIS_URL": bad})); err == nil {
			t.Errorf("ANALYSIS_URL=%q accepted", bad)
		}
	}
}

func TestScenarioLimits(t *testing.T) {
	base := map[string]string{"DATABASE_URL": "postgres://x"}
	cfg, err := LoadFrom(env(base))
	if err != nil || cfg.MaxSnapshots != 1000 || cfg.MaxConcurrentSimulations != 2 {
		t.Fatalf("defaults = %d, %d (err %v)", cfg.MaxSnapshots, cfg.MaxConcurrentSimulations, err)
	}
	cfg, err = LoadFrom(env(map[string]string{"DATABASE_URL": "postgres://x", "SCENARIO_MAX_SNAPSHOTS": "5", "SCENARIO_MAX_CONCURRENT_SIMULATIONS": "4"}))
	if err != nil || cfg.MaxSnapshots != 5 || cfg.MaxConcurrentSimulations != 4 {
		t.Fatalf("override = %d, %d (err %v)", cfg.MaxSnapshots, cfg.MaxConcurrentSimulations, err)
	}
	for k, bad := range map[string][]string{
		"SCENARIO_MAX_SNAPSHOTS":              {"0", "-1", "100001", "many", "1.5"},
		"SCENARIO_MAX_CONCURRENT_SIMULATIONS": {"0", "9", "x"},
	} {
		for _, v := range bad {
			if _, err := LoadFrom(env(map[string]string{"DATABASE_URL": "postgres://x", k: v})); err == nil {
				t.Errorf("%s=%q was accepted", k, v)
			}
		}
	}
}
