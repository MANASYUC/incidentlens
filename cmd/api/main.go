// Command api runs the IncidentLens HTTP API.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/MANASYUC/incidentlens/internal/alerts"
	"github.com/MANASYUC/incidentlens/internal/config"
	"github.com/MANASYUC/incidentlens/internal/httpapi"
	"github.com/MANASYUC/incidentlens/internal/incidents"
	"github.com/MANASYUC/incidentlens/internal/investigate"
	"github.com/MANASYUC/incidentlens/internal/otlp"
	"github.com/MANASYUC/incidentlens/internal/queue"
	"github.com/MANASYUC/incidentlens/internal/scenarios"
	"github.com/MANASYUC/incidentlens/internal/storage"
)

// version is overridden at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(logger); err != nil {
		logger.Error("api exited", "err", err)
		os.Exit(1)
	}
}

func run(logger *slog.Logger) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if err := cfg.ValidateAPI(); err != nil {
		return err
	}

	// ctx is cancelled on Ctrl-C or `docker stop` (SIGTERM).
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	api := httpapi.NewServer(nil, logger, version)
	var otlpSrv *http.Server
	if cfg.DatabaseURL != "" {
		poolCfg, err := pgxpool.ParseConfig(cfg.DatabaseURL)
		if err != nil {
			return err
		}
		// A runaway query gives its connection back instead of holding it.
		poolCfg.ConnConfig.RuntimeParams["statement_timeout"] = "15000"
		pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
		if err != nil {
			return err
		}
		defer pool.Close()
		q := queue.New(pool)
		q.MaxPending = cfg.MaxPendingJobs
		rules := incidents.DefaultRules().With(cfg.MaxErrorRate, cfg.MaxP95Ms, cfg.MaxP95ByService)
		collector := investigate.NewCollector(pool, rules)
		api = httpapi.NewServer(pool, logger, version).WithDeps(httpapi.Deps{
			Store:          storage.New(pool),
			Queue:          q,
			IngestToken:    cfg.IngestToken,
			Incidents:      incidents.NewStore(pool),
			Evidence:       collector,
			Reports:        &investigate.Reports{Pool: pool, Collector: collector, Logger: logger},
			Rules:          rules,
			Investigations: investigate.NewJobs(pool),
			AIModel:        aiModel(cfg),
			AIDailyLimit:   cfg.AIDailyLimit,
			Scenarios:      demoController(cfg, pool),
			Alerts:         alerts.NewStore(pool),
			Auth:           httpapi.NewAuth(cfg.DashboardToken, cfg.AdminToken, cfg.SessionSecret, cfg.TrustProxy),
		})
		if cfg.DashboardToken == "" {
			logger.Warn("DASHBOARD_TOKEN not set; anyone who can reach the API can read telemetry")
		}
		// OTLP/HTTP receiver on its own port (4318 by convention), so any
		// OpenTelemetry SDK or Collector can export here unchanged.
		otlpMux := http.NewServeMux()
		(&otlp.Receiver{Queue: q, Logger: logger}).Routes(otlpMux)
		otlpSrv = &http.Server{
			Addr:              cfg.OTLPAddr,
			Handler:           api.Observe("/otlp", httpapi.RequireBearer(cfg.IngestToken, otlpMux)),
			ReadHeaderTimeout: 5 * time.Second,
			ReadTimeout:       30 * time.Second,
			WriteTimeout:      30 * time.Second,
			IdleTimeout:       2 * time.Minute,
		}
		if cfg.IngestToken == "" {
			logger.Warn("INGEST_TOKEN not set; telemetry ingestion accepts unauthenticated requests")
		}
	} else {
		logger.Warn("DATABASE_URL not set; only /healthz and /readyz are served")
	}

	srv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           api.Routes(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      45 * time.Second, // starting a scenario calls four services
		IdleTimeout:       2 * time.Minute,
	}

	errCh := make(chan error, 2)
	go func() {
		logger.Info("listening", "addr", cfg.HTTPAddr, "version", version)
		errCh <- srv.ListenAndServe()
	}()
	if otlpSrv != nil {
		go func() {
			logger.Info("OTLP/HTTP receiver listening", "addr", cfg.OTLPAddr)
			errCh <- otlpSrv.ListenAndServe()
		}()
	}

	select {
	case err := <-errCh:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-ctx.Done():
		logger.Info("shutting down")
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()
	if otlpSrv != nil {
		_ = otlpSrv.Shutdown(shutdownCtx)
	}
	return srv.Shutdown(shutdownCtx)
}

// aiModel is the model AI investigations will use, or "" when they are off.
func aiModel(cfg config.Config) string {
	if !cfg.AIEnabled {
		return ""
	}
	return cfg.AIModel
}

// demoController is nil, which turns the demo controls off, unless the demo
// services are configured.
func demoController(cfg config.Config, pool *pgxpool.Pool) *scenarios.Controller {
	if cfg.DemoCheckoutURL == "" || cfg.DemoAdminToken == "" {
		return nil
	}
	return &scenarios.Controller{Pool: pool, Targets: scenarios.Targets{
		Checkout: cfg.DemoCheckoutURL, Payment: cfg.DemoPaymentURL,
		Inventory: cfg.DemoInventoryURL, Traffic: cfg.DemoTrafficURL,
		AdminToken: cfg.DemoAdminToken,
	}}
}
