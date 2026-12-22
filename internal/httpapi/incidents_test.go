package httpapi

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/MANASYUC/incidentlens/internal/incidents"
	"github.com/MANASYUC/incidentlens/internal/scenarios"
	"github.com/MANASYUC/incidentlens/internal/testdb"
)

func TestIncidentAndDemoEndpoints(t *testing.T) {
	pool := testdb.New(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	demo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer demo-tok" {
			http.Error(w, "unauthorized", 401)
		}
	}))
	defer demo.Close()
	h := NewServer(pool, logger, "test").WithDeps(Deps{
		Incidents: incidents.NewStore(pool),
		Scenarios: &scenarios.Controller{Pool: pool, Targets: scenarios.Targets{
			Checkout: demo.URL, Payment: demo.URL, Inventory: demo.URL, Traffic: demo.URL, AdminToken: "demo-tok"}},
		DemoAdminToken: "demo-tok",
	}).Routes()
	do := func(method, path, token, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	for _, c := range []struct {
		method, path, token, body string
		want                      int
	}{
		{"GET", "/v1/incidents", "", "", 200},
		{"GET", "/v1/incidents?status=active", "", "", 200},
		{"GET", "/v1/incidents?status=bogus", "", "", 400},
		{"GET", "/v1/incidents/42", "", "", 404},
		{"GET", "/v1/incidents/abc", "", "", 400},
		{"GET", "/v1/demo/status", "", "", 200},
		{"POST", "/v1/demo/scenarios", "", `{"scenario":"payment_outage"}`, 401},
		{"POST", "/v1/demo/scenarios", "wrong", `{"scenario":"payment_outage"}`, 401},
		{"POST", "/v1/demo/scenarios", "demo-tok", `{"scenario":"rm_rf"}`, 400},
		{"POST", "/v1/demo/scenarios", "demo-tok", `{"scenario":"payment_outage","duration_seconds":9999}`, 400},
		{"POST", "/v1/demo/scenarios", "demo-tok", `{"scenario":"payment_outage","extra":1}`, 400},
		{"POST", "/v1/demo/scenarios", "demo-tok", `{"scenario":"payment_outage","duration_seconds":60}`, 201},
		{"POST", "/v1/demo/reset", "", "", 401},
		{"POST", "/v1/demo/reset", "demo-tok", "", 200},
	} {
		if rec := do(c.method, c.path, c.token, c.body); rec.Code != c.want {
			t.Errorf("%s %s (token %q, body %s) = %d, want %d: %s", c.method, c.path, c.token, c.body, rec.Code, c.want, rec.Body)
		}
	}

	// Without a demo token the demo routes do not exist at all.
	off := NewServer(pool, logger, "test").WithDeps(Deps{Scenarios: &scenarios.Controller{Pool: pool}}).Routes()
	rec := httptest.NewRecorder()
	off.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/demo/reset", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("demo disabled: reset = %d, want 404", rec.Code)
	}
}
