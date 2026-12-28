package httpapi

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/MANASYUC/incidentlens/internal/alerts"
	"github.com/MANASYUC/incidentlens/internal/incidents"
	"github.com/MANASYUC/incidentlens/internal/queue"
	"github.com/MANASYUC/incidentlens/internal/testdb"
)

func get(h http.Handler, path, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", path, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestPanicBecomesA500(t *testing.T) {
	var log bytes.Buffer
	s := NewServer(nil, slog.New(slog.NewTextHandler(&log, nil)), "test")
	rec := get(s.Observe("otlp", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom at pay") })), "/x", "")
	if rec.Code != 500 || !strings.Contains(rec.Body.String(), `"code":"internal"`) || strings.Contains(rec.Body.String(), "boom") {
		t.Errorf("response = %d %s, want a plain 500", rec.Code, rec.Body)
	}
	if !strings.Contains(log.String(), "boom at pay") || !strings.Contains(log.String(), "observe_test.go") {
		t.Errorf("log = %s, want the panic and where it happened", log.String())
	}

	// net/http uses this one to drop a connection on purpose.
	defer func() {
		if err, _ := recover().(error); !errors.Is(err, http.ErrAbortHandler) {
			t.Error("swallowed http.ErrAbortHandler")
		}
	}()
	get(s.Observe("otlp", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) })), "/x", "")
}

func TestMetricsEndpoint(t *testing.T) {
	pool := testdb.New(t)
	s := NewServer(pool, slog.New(slog.NewTextHandler(io.Discard, nil)), `v1"\`).WithDeps(Deps{
		Queue: queue.New(pool), Incidents: incidents.NewStore(pool), Alerts: alerts.NewStore(pool), Auth: NewAuth("viewer-token", "", "", false)})
	h := s.Routes()
	for _, sql := range []string{
		`INSERT INTO telemetry_jobs (batch_id, payload, item_count) VALUES ('b', '{}', 5)`,
		`WITH s AS (INSERT INTO services (name) VALUES ('payment') RETURNING service_id)
		 INSERT INTO incidents (fingerprint, service_id, status, title, opened_at, updated_at, first_window, last_window)
		 SELECT 'x', service_id, 'open', 'payment degraded', now(), now(), now(), now() FROM s`,
		`INSERT INTO alert_targets (target_id, kind, host, after_event_id) VALUES ('t', 'slack', 'h', 0)`,
		`INSERT INTO alerts (target_id, kind, state) VALUES ('t', 'test', 'failed')`,
	} {
		if _, err := pool.Exec(t.Context(), sql); err != nil {
			t.Fatal(err)
		}
	}
	get(h, "/healthz", "")
	get(h, "/v1/ingestion", "viewer-token")
	get(h, "/v1/ingestion", "")
	get(h, "/no/such/page-1", "viewer-token")
	get(h, "/no/such/page-2", "viewer-token")
	get(s.Observe("/otlp", http.NotFoundHandler()), "/v1/nothing", "")

	if rec := get(h, "/metrics", ""); rec.Code != 401 {
		t.Errorf("without a token: %d, want 401", rec.Code)
	}
	rec := get(h, "/metrics", "viewer-token")
	if ct := rec.Header().Get("Content-Type"); rec.Code != 200 || ct != "text/plain; version=0.0.4; charset=utf-8" {
		t.Fatalf("got %d %q", rec.Code, ct)
	}
	out := rec.Body.String()
	for _, want := range []string{
		`incidentlens_build_info{version="v1\"\\"} 1`,
		`incidentlens_http_requests_total{method="GET",route="/healthz",code="200"} 1`,
		`incidentlens_http_requests_total{method="GET",route="/v1/ingestion",code="200"} 1`,
		// Refused before it reached a route, and unknown pages: one series,
		// or anyone could make as many as they like.
		`incidentlens_http_requests_total{method="GET",route="other",code="404"} 3`,
		`incidentlens_http_request_duration_seconds_bucket{route="/healthz",le="+Inf"} 1`,
		`incidentlens_http_request_duration_seconds_count{route="/healthz"} 1`,
		`incidentlens_database_up 1`,
		`incidentlens_ingest_batches{state="pending"} 1`,
		`incidentlens_ingest_batches{state="failed"} 0`,
		`incidentlens_incidents_active{status="open"} 1`,
		`incidentlens_alerts_last_24h{state="failed"} 1`,
		`# TYPE incidentlens_http_request_duration_seconds histogram`,
		`process_start_time_seconds `,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("no line %q", want)
		}
	}
	for line := range strings.Lines(out) {
		if !strings.HasPrefix(line, "#") && len(strings.Fields(line)) != 2 {
			t.Errorf("not a sample: %q", line)
		}
	}
	if t.Failed() {
		t.Log(out)
	}

	pool.Close() // the database is down: still say so instead of failing
	if rec := get(h, "/metrics", "viewer-token"); rec.Code != 200 || !strings.Contains(rec.Body.String(), "incidentlens_database_up 0") {
		t.Errorf("with the database down: %d", rec.Code)
	}
}
