package httpapi

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/MANASYUC/incidentlens/internal/incidents"
	"github.com/MANASYUC/incidentlens/internal/investigate"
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
		Incidents:      incidents.NewStore(pool),
		Evidence:       investigate.NewCollector(pool, incidents.DefaultRules()),
		Investigations: investigate.NewJobs(pool),
		Scenarios: &scenarios.Controller{Pool: pool, Targets: scenarios.Targets{
			Checkout: demo.URL, Payment: demo.URL, Inventory: demo.URL, Traffic: demo.URL, AdminToken: "demo-tok"}},
		Auth: NewAuth("", "demo-tok", "", false),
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

	// An incident with no telemetry behind it: the report is inconclusive
	// rather than an error.
	if _, err := pool.Exec(t.Context(), `
		WITH s AS (INSERT INTO services (name) VALUES ('payment') RETURNING service_id)
		INSERT INTO incidents (incident_id, fingerprint, service_id, status, title, opened_at, updated_at, first_window, last_window)
		SELECT 7, 'x:payment:health', service_id, 'open', 'payment degraded', now(), now(), now(), now() FROM s`); err != nil {
		t.Fatal(err)
	}
	if rec := do("GET", "/v1/incidents/7/report", "", ""); rec.Code != 200 ||
		!strings.Contains(rec.Body.String(), `"inconclusive":true`) || !strings.Contains(rec.Body.String(), `"problems":[]`) ||
		strings.Contains(rec.Body.String(), `ids":null`) {
		t.Errorf("report for an incident without telemetry = %d %s", rec.Code, rec.Body)
	}

	if rec := do("GET", "/v1/incidents/7", "", ""); !strings.Contains(rec.Body.String(), `"rules":{"max_error_rate":0.05,"max_p95_ms":500,`) ||
		!strings.Contains(rec.Body.String(), `"kind":"health"`) {
		t.Errorf("incident = %s, want the limits it was judged by", rec.Body)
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
		{"GET", "/v1/incidents/42/report", "", "", 404},
		{"GET", "/v1/incidents/0/report", "", "", 400},
		{"GET", "/v1/incidents/7/investigations", "", "", 200},
		{"POST", "/v1/incidents/7/investigations", "", "", 401},
		{"POST", "/v1/incidents/7/investigations", "demo-tok", "", 503}, // AI off
		{"POST", "/v1/incidents/7/close", "", "", 401},
		{"POST", "/v1/incidents/42/close", "demo-tok", "", 404},
		{"POST", "/v1/incidents/7/close", "demo-tok", "", 204},
		{"POST", "/v1/incidents/7/close", "demo-tok", "", 409},
		{"GET", "/v1/investigations/1", "", "", 404},
		{"GET", "/v1/investigations/x", "", "", 400},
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

	// With AI on, a request is queued once; repeating it returns the same job.
	ai := NewServer(pool, logger, "test").WithDeps(Deps{
		Incidents: incidents.NewStore(pool), Investigations: investigate.NewJobs(pool),
		AIModel: "claude-opus-5-6", AIDailyLimit: 1, Auth: NewAuth("", "demo-tok", "", false),
	}).Routes()
	post := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", path, nil)
		req.Header.Set("Authorization", "Bearer demo-tok")
		rec := httptest.NewRecorder()
		ai.ServeHTTP(rec, req)
		return rec
	}
	if rec := post("/v1/incidents/7/investigations"); rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"state":"pending"`) {
		t.Errorf("first request = %d %s", rec.Code, rec.Body)
	}
	if rec := post("/v1/incidents/7/investigations"); rec.Code != http.StatusOK {
		t.Errorf("repeat request = %d, want 200 with the queued job", rec.Code)
	}
	// The daily cap counts finished runs too, and only blocks new ones.
	if _, err := pool.Exec(t.Context(), `UPDATE investigations SET state = 'failed'`); err != nil {
		t.Fatal(err)
	}
	if rec := post("/v1/incidents/7/investigations"); rec.Code != http.StatusTooManyRequests || !strings.Contains(rec.Body.String(), "ai_daily_limit") {
		t.Errorf("over the daily cap = %d %s", rec.Code, rec.Body)
	}
	if rec := post("/v1/incidents/4242/investigations"); rec.Code != http.StatusNotFound {
		t.Errorf("unknown incident = %d", rec.Code)
	}
	rec := httptest.NewRecorder()
	ai.ServeHTTP(rec, httptest.NewRequest("GET", "/v1/incidents/7/investigations", nil))
	if !strings.Contains(rec.Body.String(), `"enabled":true`) || !strings.Contains(rec.Body.String(), `"investigation_id":1`) {
		t.Errorf("list = %s", rec.Body)
	}

	// Without a demo token the demo routes do not exist at all.
	off := NewServer(pool, logger, "test").WithDeps(Deps{Scenarios: &scenarios.Controller{Pool: pool}}).Routes()
	rec = httptest.NewRecorder()
	off.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/demo/reset", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("demo disabled: reset = %d, want 404", rec.Code)
	}
}
