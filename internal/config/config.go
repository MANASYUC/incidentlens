// Package config loads process configuration from environment variables.
//
// Keeping this in one place means every binary (api, worker, ...) reads
// settings the same way, and tests can build a Config directly.
package config

import (
	"fmt"
	"os"
	"strconv"
	"time"
)

// Config holds settings shared by IncidentLens processes.
type Config struct {
	// HTTPAddr is the address the API listens on, e.g. ":8080".
	HTTPAddr string
	// OTLPAddr is where the OTLP/HTTP receiver listens, e.g. ":4318".
	OTLPAddr string
	// DatabaseURL is a PostgreSQL connection string. Empty means "no database",
	// which is allowed so the API can start for quick local experiments.
	DatabaseURL string
	// ShutdownTimeout bounds how long in-flight requests get to finish on exit.
	ShutdownTimeout time.Duration
	// IngestToken guards POST /v1/telemetry/batches. Empty disables auth.
	IngestToken string
	// WorkerConcurrency is the number of goroutines processing jobs.
	WorkerConcurrency int
	// Retention is how long raw telemetry is kept.
	Retention time.Duration
	// MaxPendingJobs bounds the ingestion queue.
	MaxPendingJobs int
	// Environment names this deployment in incident fingerprints, e.g. "prod".
	Environment string
	// DetectInterval is how often the incident detector evaluates services.
	DetectInterval time.Duration
	// DemoAdminToken guards the demo scenario endpoints. Empty disables them.
	DemoAdminToken string
	// Demo service base URLs the scenario controller may call.
	DemoCheckoutURL, DemoPaymentURL, DemoInventoryURL, DemoTrafficURL string
	// AIEnabled turns on AI investigations. It defaults to on when
	// ANTHROPIC_API_KEY is set; AI_ENABLED=true also allows an `ant auth
	// login` profile, and AI_ENABLED=false turns it off.
	AIEnabled bool
	// AIModel and AIEffort configure the investigator.
	AIModel, AIEffort string
}

// Load reads configuration from the environment, applying defaults.
func Load() (Config, error) {
	cfg := Config{
		HTTPAddr:          getenv("HTTP_ADDR", ":8080"),
		OTLPAddr:          getenv("OTLP_ADDR", ":4318"),
		DatabaseURL:       os.Getenv("DATABASE_URL"),
		IngestToken:       os.Getenv("INGEST_TOKEN"),
		ShutdownTimeout:   10 * time.Second,
		WorkerConcurrency: 4,
		Retention:         24 * time.Hour,
		MaxPendingJobs:    10000,
		Environment:       getenv("ENVIRONMENT", "local"),
		DetectInterval:    15 * time.Second,
		DemoAdminToken:    os.Getenv("DEMO_ADMIN_TOKEN"),
		DemoCheckoutURL:   os.Getenv("DEMO_CHECKOUT_URL"),
		DemoPaymentURL:    os.Getenv("DEMO_PAYMENT_URL"),
		DemoInventoryURL:  os.Getenv("DEMO_INVENTORY_URL"),
		DemoTrafficURL:    os.Getenv("DEMO_TRAFFIC_URL"),
		AIEnabled:         os.Getenv("ANTHROPIC_API_KEY") != "",
		AIModel:           getenv("AI_MODEL", "claude-opus-5-6"),
		AIEffort:          getenv("AI_EFFORT", "medium"),
	}
	var err error
	if cfg.ShutdownTimeout, err = duration("SHUTDOWN_TIMEOUT", cfg.ShutdownTimeout); err != nil {
		return Config{}, err
	}
	if cfg.Retention, err = duration("RETENTION", cfg.Retention); err != nil {
		return Config{}, err
	}
	if cfg.DetectInterval, err = duration("DETECT_INTERVAL", cfg.DetectInterval); err != nil {
		return Config{}, err
	}
	if cfg.WorkerConcurrency, err = integer("WORKER_CONCURRENCY", cfg.WorkerConcurrency, 1, 64); err != nil {
		return Config{}, err
	}
	if cfg.MaxPendingJobs, err = integer("MAX_PENDING_JOBS", cfg.MaxPendingJobs, 1, 1_000_000); err != nil {
		return Config{}, err
	}
	switch os.Getenv("AI_ENABLED") {
	case "true", "1":
		cfg.AIEnabled = true
	case "false", "0":
		cfg.AIEnabled = false
	}
	switch cfg.AIEffort {
	case "low", "medium", "high", "xhigh", "max":
	default:
		return Config{}, fmt.Errorf("AI_EFFORT must be low, medium, high, xhigh or max, got %q", cfg.AIEffort)
	}
	return cfg, nil
}

func getenv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func duration(key string, fallback time.Duration) (time.Duration, error) {
	v := os.Getenv(key)
	if v == "" {
		return fallback, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", key, err)
	}
	return d, nil
}

func integer(key string, fallback, lo, hi int) (int, error) {
	v := os.Getenv(key)
	if v == "" {
		return fallback, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < lo || n > hi {
		return 0, fmt.Errorf("%s must be an integer between %d and %d", key, lo, hi)
	}
	return n, nil
}
