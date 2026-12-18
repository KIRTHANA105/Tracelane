// Command server runs the ClearSet API (SIMULATED clearing and settlement).
//
//	server                              start the HTTP API (default)
//	server migrate up                   apply all pending migrations
//	server migrate down --drop-all-data revert every migration (destroys data)
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/clearset/backend/internal/analysis"
	"github.com/clearset/backend/internal/batch"
	"github.com/clearset/backend/internal/config"
	"github.com/clearset/backend/internal/db"
	"github.com/clearset/backend/internal/health"
	"github.com/clearset/backend/internal/httpapi"
	"github.com/clearset/backend/internal/scenario"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))

	cfg, err := config.Load()
	if err != nil {
		logger.Error("invalid configuration", "error", err)
		return 2
	}
	logger = slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: cfg.LogLevel}))

	cmd := "serve"
	if len(args) > 0 {
		cmd = args[0]
	}
	switch cmd {
	case "serve":
		err = serve(cfg, logger)
	case "migrate":
		err = migrateCmd(cfg, logger, args[1:])
	default:
		err = fmt.Errorf("unknown command %q", cmd)
	}
	if err != nil {
		logger.Error("command failed", "command", cmd, "error", err)
		return 1
	}
	return 0
}

func migrateCmd(cfg config.Config, logger *slog.Logger, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: migrate up | migrate down --drop-all-data")
	}
	switch args[0] {
	case "up":
		if err := db.MigrateUp(cfg.DatabaseURL); err != nil {
			return err
		}
		v, _ := db.LatestVersion()
		logger.Info("migrations applied", "version", v)
		return nil
	case "down":
		if len(args) < 2 || args[1] != "--drop-all-data" {
			return errors.New("refusing to migrate down without --drop-all-data")
		}
		if err := db.MigrateDown(cfg.DatabaseURL); err != nil {
			return err
		}
		logger.Warn("all migrations reverted")
		return nil
	default:
		return fmt.Errorf("unknown migrate subcommand %q", args[0])
	}
}

func serve(cfg config.Config, logger *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	expected, err := db.LatestVersion()
	if err != nil {
		return err
	}
	pool, err := db.NewPool(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	runner := batch.NewRunner(pool, logger, batch.RunnerConfig{MaxConcurrent: cfg.MaxConcurrentRuns, LockTimeout: cfg.SettlementLockTimeout})
	srv := &http.Server{
		Addr: cfg.HTTPAddr,
		Handler: httpapi.NewRouter(logger, []health.Check{db.PingCheck(pool), db.SchemaCheck(pool, expected)}, pool,
			httpapi.Options{Runner: runner, Analysis: analysis.NewClient(cfg.AnalysisURL, logger),
				Scenario: scenario.Limits{MaxSnapshots: cfg.MaxSnapshots, MaxConcurrent: cfg.MaxConcurrentSimulations}}),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("api listening", "addr", cfg.HTTPAddr, "expected_schema_version", expected)
		errCh <- srv.ListenAndServe()
	}()

	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		logger.Info("shutting down")
		// Batch runs first: refuse new runs, stop running ones between
		// attempts (each ends FAILED with RUN_INTERRUPTED) and wait for them.
		// One attempt takes at most the 5 s lock timeout, plus the final write.
		runsCtx, cancelRuns := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancelRuns()
		if err := runner.Shutdown(runsCtx); err != nil {
			logger.Error("batch runs did not stop in time; they stay RUNNING until marked failed", "error", err)
		}
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return srv.Shutdown(shutdownCtx)
	}
}
