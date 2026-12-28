// Package httpapi contains the HTTP handlers for the IncidentLens API.
package httpapi

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"github.com/MANASYUC/incidentlens/internal/alerts"
	"github.com/MANASYUC/incidentlens/internal/incidents"
	"github.com/MANASYUC/incidentlens/internal/investigate"
	"github.com/MANASYUC/incidentlens/internal/queue"
	"github.com/MANASYUC/incidentlens/internal/scenarios"
	"github.com/MANASYUC/incidentlens/internal/storage"
)

// Pinger is anything that can check a dependency is reachable.
// *pgxpool.Pool satisfies it, and tests can pass a fake.
type Pinger interface {
	Ping(ctx context.Context) error
}

// Server wires handlers to their dependencies.
type Server struct {
	db      Pinger // may be nil when no database is configured
	logger  *slog.Logger
	version string
	deps    Deps
	auth    *Auth
}

// Deps are the optional dependencies of the data-plane endpoints. Routes
// whose dependency is missing are not registered.
type Deps struct {
	Store       *storage.Store
	Queue       *queue.Queue
	IngestToken string
	// Incidents serves GET /v1/incidents.
	Incidents *incidents.Store
	// Evidence serves an incident's evidence and deterministic report.
	Evidence *investigate.Collector
	// Reports serves the saved report of an incident that has ended.
	Reports *investigate.Reports
	// Rules are the detector's limits, so the dashboard can show them.
	Rules incidents.Rules
	// Investigations stores AI investigation jobs. AIModel is the model the
	// worker will use; empty means AI investigation is off.
	Investigations *investigate.Jobs
	AIModel        string
	// AIDailyLimit caps investigations started per 24 hours. Zero means no cap.
	AIDailyLimit int
	// Scenarios serves the demo endpoints. They are off when it is nil or
	// Auth has no admin token.
	Scenarios *scenarios.Controller
	// Alerts serves what was sent to Slack, Discord and other addresses.
	Alerts *alerts.Store
	// Auth guards reads and actions. Nil leaves reads open and actions off.
	Auth *Auth
}

// NewServer builds a Server. db may be nil.
func NewServer(db Pinger, logger *slog.Logger, version string) *Server {
	return &Server{db: db, logger: logger, version: version, auth: NewAuth("", "", "", false)}
}

// WithDeps attaches data-plane dependencies.
func (s *Server) WithDeps(d Deps) *Server {
	s.deps = d
	if d.Auth != nil {
		s.auth = d.Auth
	}
	return s
}

// HealthResponse is the JSON body returned by the health endpoints.
type HealthResponse struct {
	Status   string `json:"status"`
	Version  string `json:"version"`
	Database string `json:"database,omitempty"`
}

// Routes returns the HTTP handler for the API.
func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	// Go 1.22+ ServeMux supports method and path patterns directly.
	mux.HandleFunc("GET /healthz", s.handleHealth)
	mux.HandleFunc("GET /readyz", s.handleReady)
	mux.HandleFunc("GET /v1/session", s.handleGetSession)
	mux.HandleFunc("POST /v1/session", s.handleSignIn)
	mux.HandleFunc("DELETE /v1/session", s.handleSignOut)
	if s.deps.Queue != nil {
		mux.Handle("POST /v1/telemetry/batches", s.requireIngestToken(http.HandlerFunc(s.handleIngest)))
		mux.HandleFunc("GET /v1/ingestion", s.handleIngestionStats)
	}
	if s.deps.Store != nil {
		mux.HandleFunc("GET /v1/services", s.handleServices)
		mux.HandleFunc("GET /v1/services/graph", s.handleGraph)
		mux.HandleFunc("GET /v1/services/{service}/versions", s.handleVersions)
		mux.HandleFunc("GET /v1/metrics", s.handleMetrics)
		mux.HandleFunc("GET /v1/traces", s.handleTraces)
		mux.HandleFunc("GET /v1/traces/{traceID}", s.handleTrace)
		mux.HandleFunc("GET /v1/logs", s.handleLogs)
	}
	s.registerIncidents(mux)
	s.registerAlerts(mux)
	// A browser sends the session cookie by itself, so requests that change
	// something must come from the dashboard's own origin.
	csrf := http.NewCrossOriginProtection()
	csrf.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		WriteError(w, http.StatusForbidden, "cross_origin", "cross-origin request refused")
	}))
	return s.requestID(s.logRequests(csrf.Handler(s.auth.requireRead(mux))))
}

// handleHealth reports that the process is up. It never touches
// dependencies, so it stays cheap and tells you only "the process runs".
func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, HealthResponse{Status: "ok", Version: s.version})
}

// handleReady reports whether the API can serve real traffic, which
// means its database answers. It returns 503 when it cannot.
func (s *Server) handleReady(w http.ResponseWriter, r *http.Request) {
	resp := HealthResponse{Status: "ok", Version: s.version, Database: "not_configured"}
	if s.db != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := s.db.Ping(ctx); err != nil {
			s.logger.Warn("readiness check failed", "err", err)
			resp.Status, resp.Database = "unavailable", "unreachable"
			writeJSON(w, http.StatusServiceUnavailable, resp)
			return
		}
		resp.Database = "ok"
	}
	writeJSON(w, http.StatusOK, resp)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// statusRecorder captures the status code a handler wrote.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

// logRequests is middleware: it wraps every handler and logs one line per request.
func (s *Server) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		s.logger.Info("request",
			"request_id", w.Header().Get("X-Request-ID"),
			"method", r.Method,
			"path", r.URL.Path,
			"status", rec.status,
			"duration_ms", time.Since(start).Milliseconds(),
		)
	})
}
