package httpapi

import (
	"net/http"
	"strconv"

	"github.com/MANASYUC/incidentlens/internal/alerts"
)

func (s *Server) registerAlerts(mux *http.ServeMux) {
	if s.deps.Alerts == nil {
		return
	}
	mux.HandleFunc("GET /v1/alerts", s.handleAlerts)
	if s.auth.AdminToken != "" {
		mux.Handle("POST /v1/alerts/test", s.auth.requireAdmin(s.handleTestAlert))
	}
}

// AlertsResponse is GET /v1/alerts. It says where alerts go only by kind and
// host, because the whole address is a secret.
type AlertsResponse struct {
	Targets []alerts.Address `json:"targets"`
	Alerts  []alerts.Alert   `json:"alerts"`
}

func (s *Server) handleAlerts(w http.ResponseWriter, r *http.Request) {
	n, ok := limit(w, r)
	if !ok {
		return
	}
	var incident int64
	if v := r.URL.Query().Get("incident_id"); v != "" {
		var err error
		if incident, err = strconv.ParseInt(v, 10, 64); err != nil || incident <= 0 {
			WriteError(w, http.StatusBadRequest, "invalid_request", "incident_id must be a positive integer")
			return
		}
	}
	targets, err := s.deps.Alerts.Targets(r.Context())
	if err != nil {
		s.internalError(w, err)
		return
	}
	list, err := s.deps.Alerts.List(r.Context(), incident, n)
	if err != nil {
		s.internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, AlertsResponse{Targets: targets, Alerts: list})
}

// TestAlertResponse is POST /v1/alerts/test.
type TestAlertResponse struct {
	Targets int `json:"targets"` // how many addresses it goes to
}

func (s *Server) handleTestAlert(w http.ResponseWriter, r *http.Request) {
	n, err := s.deps.Alerts.SendTest(r.Context())
	if err != nil {
		s.internalError(w, err)
		return
	}
	if n == 0 {
		WriteError(w, http.StatusConflict, "no_targets", "no alert address is set; add ALERT_WEBHOOK_URL to the server's settings")
		return
	}
	writeJSON(w, http.StatusAccepted, TestAlertResponse{Targets: n})
}
