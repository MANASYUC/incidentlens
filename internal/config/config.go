// Package config loads process configuration from environment variables.
//
// Keeping this in one place means every binary (api, worker, ...) reads
// settings the same way, and tests can build a Config directly.
package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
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
	// Detection limits: the share of failed requests (0 to 1) and the p95
	// latency above which a service is unhealthy, and a latency limit of
	// their own for services that are slow by design.
	MaxErrorRate    float64
	MaxP95Ms        float64
	MaxP95ByService map[string]float64
	// AlertWebhookURL is where to say that an incident opened or ended: a
	// comma-separated list of Slack, Discord or other addresses. The addresses
	// and AlertWebhookSecret, which signs messages, are secrets.
	AlertWebhookURL, AlertWebhookSecret string
	// AlertEnvironments limits alerts to these environments. Empty means all.
	AlertEnvironments []string
	// DashboardURL is where people open the dashboard, for links in alerts.
	DashboardURL string
	// Production makes ValidateAPI refuse to start with unsafe settings.
	Production bool
	// DashboardToken protects every read. Empty leaves reads open.
	DashboardToken string
	// AdminToken guards actions: demo scenarios and AI investigations. It
	// falls back to DemoAdminToken, so local setups need only one.
	AdminToken string
	// SessionSecret signs dashboard sessions. Empty means a random key, so
	// sessions end when the API restarts.
	SessionSecret string
	// TrustProxy says a reverse proxy sets the X-Forwarded-* headers.
	TrustProxy bool
	// DemoAdminToken is what the demo services' own fault controls expect.
	DemoAdminToken string
	// Demo service base URLs the scenario controller may call. Without
	// DemoCheckoutURL the demo controls are off.
	DemoCheckoutURL, DemoPaymentURL, DemoInventoryURL, DemoTrafficURL string
	// AIEnabled turns on AI investigations. It defaults to on when
	// ANTHROPIC_API_KEY is set; AI_ENABLED=true also allows an `ant auth
	// login` profile, and AI_ENABLED=false turns it off.
	AIEnabled bool
	// AIModel and AIEffort configure the investigator.
	AIModel, AIEffort string
	// AIDailyLimit caps AI investigations started per 24 hours (0 = no cap).
	AIDailyLimit int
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
		Production:        os.Getenv("PRODUCTION") == "true",
		DashboardToken:    os.Getenv("DASHBOARD_TOKEN"),
		AdminToken:        getenv("ADMIN_TOKEN", os.Getenv("DEMO_ADMIN_TOKEN")),
		SessionSecret:     os.Getenv("SESSION_SECRET"),
		TrustProxy:        os.Getenv("TRUST_PROXY") == "true",
		DemoAdminToken:    os.Getenv("DEMO_ADMIN_TOKEN"),
		DemoCheckoutURL:   os.Getenv("DEMO_CHECKOUT_URL"),
		DemoPaymentURL:    os.Getenv("DEMO_PAYMENT_URL"),
		DemoInventoryURL:  os.Getenv("DEMO_INVENTORY_URL"),
		DemoTrafficURL:    os.Getenv("DEMO_TRAFFIC_URL"),
		AIEnabled:         os.Getenv("ANTHROPIC_API_KEY") != "",
		AIModel:           getenv("AI_MODEL", "claude-opus-5-6"),
		AIEffort:          getenv("AI_EFFORT", "medium"),
		AIDailyLimit:      50,

		AlertWebhookURL:    os.Getenv("ALERT_WEBHOOK_URL"),
		AlertWebhookSecret: os.Getenv("ALERT_WEBHOOK_SECRET"),
		AlertEnvironments:  environments("ALERT_ENVIRONMENTS"),
		DashboardURL:       os.Getenv("DASHBOARD_URL"),
	}
	var err error
	if u := cfg.DashboardURL; u != "" && !strings.HasPrefix(u, "https://") && !strings.HasPrefix(u, "http://") {
		return Config{}, fmt.Errorf("DASHBOARD_URL must begin with https:// or http://, got %q", u)
	}
	if cfg.ShutdownTimeout, err = duration("SHUTDOWN_TIMEOUT", cfg.ShutdownTimeout); err != nil {
		return Config{}, err
	}
	if cfg.Retention, err = duration("RETENTION", cfg.Retention); err != nil {
		return Config{}, err
	}
	if cfg.DetectInterval, err = duration("DETECT_INTERVAL", cfg.DetectInterval); err != nil {
		return Config{}, err
	}
	percent, err := number("DETECT_ERROR_PERCENT", 5, 0.1, 100)
	if err != nil {
		return Config{}, err
	}
	cfg.MaxErrorRate = percent / 100
	if cfg.MaxP95Ms, err = number("DETECT_P95_MS", 500, 1, 3_600_000); err != nil {
		return Config{}, err
	}
	if cfg.MaxP95ByService, err = limits("DETECT_P95_MS_BY_SERVICE"); err != nil {
		return Config{}, err
	}
	if cfg.WorkerConcurrency, err = integer("WORKER_CONCURRENCY", cfg.WorkerConcurrency, 1, 64); err != nil {
		return Config{}, err
	}
	if cfg.MaxPendingJobs, err = integer("MAX_PENDING_JOBS", cfg.MaxPendingJobs, 1, 1_000_000); err != nil {
		return Config{}, err
	}
	if cfg.AIDailyLimit, err = integer("AI_DAILY_LIMIT", cfg.AIDailyLimit, 0, 100_000); err != nil {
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

const minSecretLen = 24

// ValidateAPI reports every setting that would make a production API
// unsafe: missing, short, well-known or shared secrets. Outside production
// it allows anything, so local setups need no configuration.
func (c Config) ValidateAPI() error {
	if !c.Production {
		return nil
	}
	var errs []error
	seen := map[string]string{}
	for _, s := range []struct{ name, value string }{
		{"DASHBOARD_TOKEN", c.DashboardToken},
		{"ADMIN_TOKEN", c.AdminToken},
		{"INGEST_TOKEN", c.IngestToken},
		{"SESSION_SECRET", c.SessionSecret},
	} {
		switch {
		case s.value == "":
			errs = append(errs, fmt.Errorf("%s is required", s.name))
		case len(s.value) < minSecretLen: // also catches the dev-* defaults
			errs = append(errs, fmt.Errorf("%s must be at least %d characters", s.name, minSecretLen))
		case seen[s.value] != "":
			errs = append(errs, fmt.Errorf("%s must differ from %s", s.name, seen[s.value]))
		}
		if s.value != "" {
			seen[s.value] = s.name
		}
	}
	if c.DatabaseURL == "" {
		errs = append(errs, errors.New("DATABASE_URL is required"))
	}
	if len(errs) > 0 {
		return fmt.Errorf("unsafe production settings: %w", errors.Join(errs...))
	}
	return nil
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

func number(key string, fallback, lo, hi float64) (float64, error) {
	v := os.Getenv(key)
	if v == "" {
		return fallback, nil
	}
	n, err := strconv.ParseFloat(v, 64)
	if err != nil || !(n >= lo && n <= hi) {
		return 0, fmt.Errorf("%s must be a number between %g and %g", key, lo, hi)
	}
	return n, nil
}

// limits parses "reports=5000,uploads=3000".
func limits(key string) (map[string]float64, error) {
	out := map[string]float64{}
	for part := range strings.SplitSeq(os.Getenv(key), ",") {
		if strings.TrimSpace(part) == "" {
			continue
		}
		name, value, ok := strings.Cut(part, "=")
		n, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
		if name = strings.TrimSpace(name); !ok || name == "" || err != nil || !(n > 0) {
			return nil, fmt.Errorf("%s must look like reports=5000,uploads=3000, got %q", key, part)
		}
		out[name] = n
	}
	return out, nil
}

// environments parses "production,staging".
func environments(key string) []string {
	var out []string
	for name := range strings.SplitSeq(os.Getenv(key), ",") {
		switch name = strings.ToLower(strings.TrimSpace(name)); name {
		case "":
		case "prod":
			out = append(out, "production")
		default:
			out = append(out, name)
		}
	}
	return out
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
