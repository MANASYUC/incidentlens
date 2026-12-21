// Command worker processes queued telemetry. Later phases add the incident
// detector and AI investigator as separate loops in the same process, each
// independent so a slow one cannot stall the others.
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

	"github.com/MANASYUC/incidentlens/internal/config"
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
	logger.Info("worker started", "concurrency", cfg.WorkerConcurrency, "retention", cfg.Retention.String())

	var wg sync.WaitGroup
	wg.Go(func() { w.Run(ctx) })
	wg.Go(func() { w.Maintain(ctx, cfg.Retention) })
	wg.Wait()
	logger.Info("worker stopped")
	return nil
}
