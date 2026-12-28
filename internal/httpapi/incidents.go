package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/MANASYUC/incidentlens/internal/incidents"
	"github.com/MANASYUC/incidentlens/internal/investigate"
	"github.com/MANASYUC/incidentlens/internal/scenarios"
	"github.com/MANASYUC/incidentlens/internal/storage"
)

func (s *Server) registerIncidents(mux *http.ServeMux) {
	if s.deps.Incidents != nil {
		mux.HandleFunc("GET /v1/incidents", s.handleIncidents)
		mux.HandleFunc("GET /v1/incidents/{id}", s.handleIncident)
		if s.auth.AdminToken != "" {
			mux.Handle("POST /v1/incidents/{id}/close", s.auth.requireAdmin(s.handleCloseIncident))
		}
	}
	if s.deps.Evidence != nil {
		mux.HandleFunc("GET /v1/incidents/{id}/report", s.handleReport)
	}
	if s.deps.Investigations != nil {
		mux.HandleFunc("GET /v1/incidents/{id}/investigations", s.handleInvestigations)
		mux.HandleFunc("GET /v1/investigations/{id}", s.handleInvestigation)
		// A model call costs money, so starting one needs the admin token.
		if s.auth.AdminToken != "" {
			mux.Handle("POST /v1/incidents/{id}/investigations", s.auth.requireAdmin(s.handleStartInvestigation))
		}
	}
	if s.demoEnabled() {
		mux.HandleFunc("GET /v1/demo/status", s.handleDemoStatus)
		mux.Handle("POST /v1/demo/scenarios", s.auth.requireAdmin(s.handleStartScenario))
		mux.Handle("POST /v1/demo/reset", s.auth.requireAdmin(s.handleDemoReset))
	}
}

func (s *Server) demoEnabled() bool {
	return s.deps.Scenarios != nil && s.auth.AdminToken != ""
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
	writeJSON(w, http.StatusOK, map[string]any{"incidents": out, "rules": s.rules("")})
}

// RulesResponse are the detector's limits, as they apply to one service.
type RulesResponse struct {
	MaxErrorRate  float64 `json:"max_error_rate"`
	MaxP95Ms      float64 `json:"max_p95_ms"`
	MinRequests   int     `json:"min_requests"`
	MinBad        int     `json:"min_bad"`
	OpenAfter     int     `json:"open_after"`
	ResolveAfter  int     `json:"resolve_after"`
	WindowSeconds int     `json:"window_seconds"`
}

func (s *Server) rules(service string) RulesResponse {
	r := s.deps.Rules
	if r.OpenAfter == 0 {
		r = incidents.DefaultRules()
	}
	r = r.For(service)
	return RulesResponse{r.MaxErrorRate, r.MaxP95Ms, r.MinRequests, r.MinBad, r.OpenAfter, r.ResolveAfter, int(storage.WindowSize.Seconds())}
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
// and the evidence it was computed from. It is recomputed on every request
// until the incident has ended, and read from storage after that.
type ReportResponse struct {
	Kind     string                `json:"kind"`
	Report   investigate.Report    `json:"report"`
	Evidence *investigate.Evidence `json:"evidence"`
	Problems []investigate.Problem `json:"problems"`
	// SavedAt is when a saved report was written; null for a live one.
	SavedAt *time.Time `json:"saved_at"`
}

func (s *Server) handleReport(w http.ResponseWriter, r *http.Request) {
	id, ok := incidentID(w, r)
	if !ok {
		return
	}
	if s.deps.Reports != nil {
		saved, err := s.deps.Reports.Saved(r.Context(), id)
		if err != nil {
			s.internalError(w, err)
			return
		}
		if saved != nil {
			writeReport(w, saved.Report, saved.Evidence, &saved.SavedAt)
			return
		}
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
	writeReport(w, investigate.Deterministic(e), e, nil)
}

func writeReport(w http.ResponseWriter, rep investigate.Report, e *investigate.Evidence, savedAt *time.Time) {
	problems := investigate.Validate(rep, e)
	if problems == nil {
		problems = []investigate.Problem{}
	}
	writeJSON(w, http.StatusOK, ReportResponse{Kind: "deterministic", Report: rep, Evidence: e, Problems: problems, SavedAt: savedAt})
}

// handleCloseIncident ends an active incident by hand.
func (s *Server) handleCloseIncident(w http.ResponseWriter, r *http.Request) {
	id, ok := incidentID(w, r)
	if !ok {
		return
	}
	switch err := s.deps.Incidents.Close(r.Context(), id); {
	case errors.Is(err, incidents.ErrNotFound):
		WriteError(w, http.StatusNotFound, "not_found", "incident not found")
	case errors.Is(err, incidents.ErrNotActive):
		WriteError(w, http.StatusConflict, "not_active", "this incident has already ended")
	case err != nil:
		s.internalError(w, err)
	default:
		s.logger.Info("incident closed by hand", "incident_id", id)
		w.WriteHeader(http.StatusNoContent)
	}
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
	writeJSON(w, http.StatusOK, struct {
		*incidents.Detail
		Rules RulesResponse `json:"rules"`
	}{d, s.rules(d.Service)})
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

// InvestigationsResponse is GET /v1/incidents/{id}/investigations.
type InvestigationsResponse struct {
	// Enabled says whether AI investigation is configured on this server.
	Enabled        bool                        `json:"enabled"`
	Model          string                      `json:"model,omitempty"`
	Investigations []investigate.Investigation `json:"investigations"`
}

func (s *Server) handleInvestigations(w http.ResponseWriter, r *http.Request) {
	id, ok := incidentID(w, r)
	if !ok {
		return
	}
	list, err := s.deps.Investigations.List(r.Context(), id, 20)
	if err != nil {
		s.internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, InvestigationsResponse{Enabled: s.deps.AIModel != "", Model: s.deps.AIModel, Investigations: list})
}

func (s *Server) handleStartInvestigation(w http.ResponseWriter, r *http.Request) {
	id, ok := incidentID(w, r)
	if !ok {
		return
	}
	if s.deps.AIModel == "" {
		WriteError(w, http.StatusServiceUnavailable, "ai_disabled",
			"AI investigation is off; set ANTHROPIC_API_KEY and restart the stack to turn it on")
		return
	}
	if _, err := s.deps.Incidents.Get(r.Context(), id); errors.Is(err, incidents.ErrNotFound) {
		WriteError(w, http.StatusNotFound, "not_found", "incident not found")
		return
	} else if err != nil {
		s.internalError(w, err)
		return
	}
	inv, created, err := s.deps.Investigations.Request(r.Context(), id, s.deps.AIModel, s.deps.AIDailyLimit)
	if errors.Is(err, investigate.ErrDailyLimit) {
		WriteError(w, http.StatusTooManyRequests, "ai_daily_limit",
			fmt.Sprintf("the limit of %d AI investigations in 24 hours is used up (AI_DAILY_LIMIT)", s.deps.AIDailyLimit))
		return
	}
	if err != nil {
		s.internalError(w, err)
		return
	}
	status := http.StatusAccepted
	if !created {
		status = http.StatusOK // one is already queued or running
	}
	if created {
		s.logger.Info("investigation requested", "incident_id", id, "investigation_id", inv.ID, "model", inv.Model)
	}
	writeJSON(w, status, inv)
}

func (s *Server) handleInvestigation(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		WriteError(w, http.StatusBadRequest, "invalid_request", "investigation id must be a positive integer")
		return
	}
	inv, err := s.deps.Investigations.Get(r.Context(), id)
	if errors.Is(err, investigate.ErrNoInvestigation) {
		WriteError(w, http.StatusNotFound, "not_found", "investigation not found")
		return
	}
	if err != nil {
		s.internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, inv)
}
