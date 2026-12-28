// Command worker processes queued telemetry and runs the incident detector.
// Each is a separate loop in the same process, independent so a slow one
// cannot stall the others.
package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/MANASYUC/incidentlens/internal/alerts"
	"github.com/MANASYUC/incidentlens/internal/config"
	"github.com/MANASYUC/incidentlens/internal/incidents"
	"github.com/MANASYUC/incidentlens/internal/investigate"
	"github.com/MANASYUC/incidentlens/internal/queue"
	"github.com/MANASYUC/incidentlens/internal/storage"
	"github.com/MANASYUC/incidentlens/internal/worker"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(logger); err != nil {
		logger.Error("worker exited", "err", err)
		os.Exit(1)
	}
}

func run(logger *slog.Logger) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if cfg.DatabaseURL == "" {
		return errors.New("DATABASE_URL is required")
	}
	// Read before anything starts, so a typo in an address stops the worker
	// with a clear message and not in the middle of the first incident.
	targets, err := alerts.ParseTargets(cfg.AlertWebhookURL, cfg.AlertWebhookSecret)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := pgxpool.New(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	store := storage.New(pool)
	q := queue.New(pool)

	w := worker.New(worker.Config{Concurrency: cfg.WorkerConcurrency}, q, store, logger)
	logger.Info("worker started", "concurrency", cfg.WorkerConcurrency, "environment", cfg.Environment, "detect_interval", cfg.DetectInterval.String(), "retention", cfg.Retention.String())

	var wg sync.WaitGroup
	wg.Go(func() { w.Run(ctx) })
	wg.Go(func() { w.Maintain(ctx, cfg.Retention) })
	rules := incidents.DefaultRules().With(cfg.MaxErrorRate, cfg.MaxP95Ms, cfg.MaxP95ByService)
	det := &incidents.Detector{Pool: pool, Rules: rules, Environment: cfg.Environment, Logger: logger}
	wg.Go(func() { det.Run(ctx, cfg.DetectInterval) })
	collector := investigate.NewCollector(pool, rules)
	reports := &investigate.Reports{Pool: pool, Collector: collector, Logger: logger}
	wg.Go(func() { reports.Run(ctx) })
	// Without an address it still runs once, to retire the ones it had.
	alerter := &alerts.Runner{Pool: pool, Targets: targets, Environments: cfg.AlertEnvironments, DashboardURL: cfg.DashboardURL,
		Collector: collector, Logger: logger.With("component", "alerts")}
	logger.Info("alerts", "targets", targets, "environments", cfg.AlertEnvironments)
	wg.Go(func() { alerter.Run(ctx) })
	if cfg.AIEnabled {
		inv := &investigate.Runner{
			Jobs:         investigate.NewJobs(pool),
			Collector:    collector,
			Investigator: investigator(cfg),
			Logger:       logger.With("component", "investigator"),
		}
		logger.Info("AI investigation on", "model", cfg.AIModel, "effort", cfg.AIEffort)
		wg.Go(func() { inv.Run(ctx) })
	} else {
		logger.Info("AI investigation off: set ANTHROPIC_API_KEY to turn it on")
	}
	wg.Wait()
	logger.Info("worker stopped")
	return nil
}

// investigator is Claude, or the keyless stub when AI_MODEL=stub.
func investigator(cfg config.Config) investigate.Investigator {
	if cfg.AIModel == investigate.StubModel {
		return investigate.Stub{}
	}
	return investigate.NewClaude(cfg.AIModel, cfg.AIEffort)
}
