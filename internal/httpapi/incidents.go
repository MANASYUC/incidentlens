package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/MANASYUC/incidentlens/internal/incidents"
	"github.com/MANASYUC/incidentlens/internal/investigate"
	"github.com/MANASYUC/incidentlens/internal/scenarios"
)

func (s *Server) registerIncidents(mux *http.ServeMux) {
	if s.deps.Incidents != nil {
		mux.HandleFunc("GET /v1/incidents", s.handleIncidents)
		mux.HandleFunc("GET /v1/incidents/{id}", s.handleIncident)
	}
	if s.deps.Evidence != nil {
		mux.HandleFunc("GET /v1/incidents/{id}/report", s.handleReport)
	}
	if s.deps.Scenarios != nil && s.deps.DemoAdminToken != "" {
		mux.HandleFunc("GET /v1/demo/status", s.handleDemoStatus)
		auth := func(h http.HandlerFunc) http.Handler { return RequireBearer(s.deps.DemoAdminToken, h) }
		mux.Handle("POST /v1/demo/scenarios", auth(s.handleStartScenario))
		mux.Handle("POST /v1/demo/reset", auth(s.handleDemoReset))
	}
}

var incidentStatuses = map[string]bool{"": true, "active": true, "open": true, "recovering": true, "resolved": true}

func (s *Server) handleIncidents(w http.ResponseWriter, r *http.Request) {
	status := r.URL.Query().Get("status")
	if !incidentStatuses[status] {
		WriteError(w, http.StatusBadRequest, "invalid_request", "status must be active, open, recovering or resolved")
		return
	}
	n, ok := limit(w, r)
	if !ok {
		return
	}
	out, err := s.deps.Incidents.List(r.Context(), status, n)
	if err != nil {
		s.internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"incidents": out})
}

func incidentID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		WriteError(w, http.StatusBadRequest, "invalid_request", "incident id must be a positive integer")
		return 0, false
	}
	return id, true
}

// ReportResponse is GET /v1/incidents/{id}/report: the deterministic report
// and the evidence it was computed from, recomputed on every request.
type ReportResponse struct {
	Kind     string                `json:"kind"`
	Report   investigate.Report    `json:"report"`
	Evidence *investigate.Evidence `json:"evidence"`
	Problems []investigate.Problem `json:"problems"`
}

func (s *Server) handleReport(w http.ResponseWriter, r *http.Request) {
	id, ok := incidentID(w, r)
	if !ok {
		return
	}
	e, err := s.deps.Evidence.Collect(r.Context(), id)
	if errors.Is(err, incidents.ErrNotFound) {
		WriteError(w, http.StatusNotFound, "not_found", "incident not found")
		return
	}
	if err != nil {
		s.internalError(w, err)
		return
	}
	rep := investigate.Deterministic(e)
	problems := investigate.Validate(rep, e)
	if problems == nil {
		problems = []investigate.Problem{}
	}
	writeJSON(w, http.StatusOK, ReportResponse{Kind: "deterministic", Report: rep, Evidence: e, Problems: problems})
}

func (s *Server) handleIncident(w http.ResponseWriter, r *http.Request) {
	id, ok := incidentID(w, r)
	if !ok {
		return
	}
	d, err := s.deps.Incidents.Get(r.Context(), id)
	if errors.Is(err, incidents.ErrNotFound) {
		WriteError(w, http.StatusNotFound, "not_found", "incident not found")
		return
	}
	if err != nil {
		s.internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

func (s *Server) handleDemoStatus(w http.ResponseWriter, r *http.Request) {
	runs, err := s.deps.Scenarios.Status(r.Context())
	if err != nil {
		s.internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"scenarios": scenarios.Catalog(), "runs": runs})
}

// StartScenarioRequest is the body of POST /v1/demo/scenarios.
type StartScenarioRequest struct {
	Scenario        string `json:"scenario"`
	DurationSeconds int    `json:"duration_seconds,omitempty"`
}

func (s *Server) handleStartScenario(w http.ResponseWriter, r *http.Request) {
	var req StartScenarioRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		WriteError(w, http.StatusBadRequest, "invalid_json", "body must be {\"scenario\": ..., \"duration_seconds\": ...}")
		return
	}
	if req.DurationSeconds < 0 || time.Duration(req.DurationSeconds)*time.Second > scenarios.MaxDuration {
		WriteError(w, http.StatusBadRequest, "invalid_request", "duration_seconds must be between 1 and 600")
		return
	}
	run, err := s.deps.Scenarios.Start(r.Context(), req.Scenario, time.Duration(req.DurationSeconds)*time.Second)
	switch {
	case errors.Is(err, scenarios.ErrUnknown):
		WriteError(w, http.StatusBadRequest, "unknown_scenario", "unknown scenario; GET /v1/demo/status lists them")
	case err != nil:
		s.logger.Error("scenario start failed", "err", err, "scenario", req.Scenario)
		WriteError(w, http.StatusBadGateway, "demo_unreachable", "could not apply the scenario to the demo services")
	default:
		s.logger.Warn("scenario started", "scenario", run.Scenario, "run_id", run.RunID, "ends_at", run.EndsAt)
		writeJSON(w, http.StatusCreated, run)
	}
}

func (s *Server) handleDemoReset(w http.ResponseWriter, r *http.Request) {
	if err := s.deps.Scenarios.Reset(r.Context()); err != nil {
		s.logger.Error("demo reset failed", "err", err)
		WriteError(w, http.StatusBadGateway, "demo_unreachable", "could not reset every demo service")
		return
	}
	s.logger.Info("demo reset")
	writeJSON(w, http.StatusOK, map[string]string{"status": "reset"})
}
