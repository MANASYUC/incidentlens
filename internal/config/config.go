// Package config loads process configuration from environment variables.
//
// Keeping this in one place means every binary (api, worker, ...) reads
// settings the same way, and tests can build a Config directly.
package config

import (
	"fmt"
	"os"
	"time"
)

// Config holds settings shared by IncidentLens processes.
type Config struct {
	// HTTPAddr is the address the API listens on, e.g. ":8080".
	HTTPAddr string
	// DatabaseURL is a PostgreSQL connection string. Empty means "no database",
	// which is allowed so the API can start for quick local experiments.
	DatabaseURL string
	// ShutdownTimeout bounds how long in-flight requests get to finish on exit.
	ShutdownTimeout time.Duration
}

// Load reads configuration from the environment, applying defaults.
func Load() (Config, error) {
	cfg := Config{
		HTTPAddr:        getenv("HTTP_ADDR", ":8080"),
		DatabaseURL:     os.Getenv("DATABASE_URL"),
		ShutdownTimeout: 10 * time.Second,
	}
	if v := os.Getenv("SHUTDOWN_TIMEOUT"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			return Config{}, fmt.Errorf("SHUTDOWN_TIMEOUT: %w", err)
		}
		cfg.ShutdownTimeout = d
	}
	return cfg, nil
}

func getenv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
