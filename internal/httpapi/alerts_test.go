package httpapi

import (
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/MANASYUC/incidentlens/internal/alerts"
	"github.com/MANASYUC/incidentlens/internal/testdb"
)

func TestAlertEndpoints(t *testing.T) {
	pool := testdb.New(t)
	h := NewServer(pool, slog.New(slog.NewTextHandler(io.Discard, nil)), "test").WithDeps(Deps{
		Alerts: alerts.NewStore(pool), Auth: NewAuth("viewer-token", "admin-token", "", false)}).Routes()
	do := func(method, path, token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	expect := func(rec *httptest.ResponseRecorder, code int, want string) {
		t.Helper()
		if rec.Code != code || !strings.Contains(rec.Body.String(), want) {
			t.Errorf("got %d %s, want %d with %s", rec.Code, rec.Body, code, want)
		}
	}
	expect(do("GET", "/v1/alerts", "viewer-token"), 200, `{"targets":[],"alerts":[]}`)
	expect(do("POST", "/v1/alerts/test", "admin-token"), 409, "no_targets")

	if _, err := pool.Exec(t.Context(), `INSERT INTO alert_targets (target_id, kind, host, after_event_id) VALUES ('t1', 'slack', 'hooks.slack.com', 0)`); err != nil {
		t.Fatal(err)
	}
	expect(do("POST", "/v1/alerts/test", "viewer-token"), 403, "forbidden")
	expect(do("POST", "/v1/alerts/test", "admin-token"), 202, `{"targets":1}`)
	expect(do("GET", "/v1/alerts", "viewer-token"), 200, `"kind":"test","incident_id":null,"state":"pending"`)
	expect(do("GET", "/v1/alerts?incident_id=5", "viewer-token"), 200, `"alerts":[]`)
	expect(do("GET", "/v1/alerts?incident_id=x", "viewer-token"), 400, "incident_id")
}
