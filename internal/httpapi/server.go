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
	metrics *serverMetrics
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
	return &Server{db: db, logger: logger, version: version, auth: NewAuth("", "", "", false), metrics: newServerMetrics()}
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
