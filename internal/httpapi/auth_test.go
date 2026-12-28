package httpapi

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/MANASYUC/incidentlens/internal/incidents"
	"github.com/MANASYUC/incidentlens/internal/investigate"
	"github.com/MANASYUC/incidentlens/internal/queue"
	"github.com/MANASYUC/incidentlens/internal/scenarios"
	"github.com/MANASYUC/incidentlens/internal/storage"
	"github.com/MANASYUC/incidentlens/internal/testdb"
)

const (
	viewTok   = "view-token"
	adminTok  = "admin-token"
	ingestTok = "ingest-token"
)

type caller struct {
	h       http.Handler
	cookies []*http.Cookie
	headers map[string]string
}

func (c caller) do(method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	for k, v := range c.headers {
		req.Header.Set(k, v)
	}
	for _, ck := range c.cookies {
		req.AddCookie(ck)
	}
	rec := httptest.NewRecorder()
	c.h.ServeHTTP(rec, req)
	return rec
}

func (c caller) bearer(token string) caller {
	c.headers = map[string]string{"Authorization": "Bearer " + token}
	return c
}

func (c caller) signIn(t *testing.T, token string) caller {
	t.Helper()
	rec := c.do("POST", "/v1/session", `{"token":"`+token+`"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("sign in = %d %s", rec.Code, rec.Body)
	}
	c.cookies = rec.Result().Cookies()
	return c
}

func quietServer(auth *Auth) *Server {
	return NewServer(nil, slog.New(slog.NewTextHandler(io.Discard, nil)), "test").WithDeps(Deps{Auth: auth})
}

// The access matrix: every kind of route against every kind of caller.
func TestAccessMatrix(t *testing.T) {
	pool := testdb.New(t)
	h := NewServer(pool, slog.New(slog.NewTextHandler(io.Discard, nil)), "test").WithDeps(Deps{
		Store: storage.New(pool), Queue: queue.New(pool), IngestToken: ingestTok,
		Incidents: incidents.NewStore(pool), Evidence: investigate.NewCollector(pool, incidents.DefaultRules()),
		Investigations: investigate.NewJobs(pool),
		Scenarios:      &scenarios.Controller{Pool: pool},
		Auth:           NewAuth(viewTok, adminTok, "", false),
	}).Routes()
	anon := caller{h: h}
	callers := []struct {
		name string
		c    caller
	}{
		{"anonymous", anon},
		{"wrong token", anon.bearer("nope")},
		{"ingest token", anon.bearer(ingestTok)},
		{"viewer token", anon.bearer(viewTok)},
		{"viewer session", anon.signIn(t, viewTok)},
		{"admin token", anon.bearer(adminTok)},
		{"admin session", anon.signIn(t, adminTok)},
	}
	const u, f = 401, 403
	for _, row := range []struct {
		method, path, body string
		want               [7]int // one per caller above
	}{
		{"GET", "/healthz", "", [7]int{200, 200, 200, 200, 200, 200, 200}},
		{"GET", "/readyz", "", [7]int{200, 200, 200, 200, 200, 200, 200}},
		{"GET", "/v1/services", "", [7]int{u, u, u, 200, 200, 200, 200}},
		{"GET", "/v1/services/graph", "", [7]int{u, u, u, 200, 200, 200, 200}},
		{"GET", "/v1/metrics", "", [7]int{u, u, u, 200, 200, 200, 200}},
		{"GET", "/v1/traces", "", [7]int{u, u, u, 200, 200, 200, 200}},
		{"GET", "/v1/traces/" + strings.Repeat("a", 32), "", [7]int{u, u, u, 404, 404, 404, 404}},
		{"GET", "/v1/logs", "", [7]int{u, u, u, 200, 200, 200, 200}},
		{"GET", "/v1/ingestion", "", [7]int{u, u, u, 200, 200, 200, 200}},
		{"GET", "/v1/incidents", "", [7]int{u, u, u, 200, 200, 200, 200}},
		{"GET", "/v1/incidents/1/report", "", [7]int{u, u, u, 404, 404, 404, 404}},
		{"GET", "/v1/investigations/1", "", [7]int{u, u, u, 404, 404, 404, 404}},
		{"GET", "/v1/demo/status", "", [7]int{u, u, u, 200, 200, 200, 200}},
		// Unknown paths say nothing about what exists.
		{"GET", "/v1/nothing-here", "", [7]int{u, u, u, 404, 404, 404, 404}},
		// Actions: the body is invalid on purpose, so 400 means "allowed in".
		{"POST", "/v1/demo/scenarios", "{", [7]int{u, u, u, f, f, 400, 400}},
		{"POST", "/v1/incidents/0/investigations", "", [7]int{u, u, u, f, f, 400, 400}},
		{"POST", "/v1/incidents/0/close", "", [7]int{u, u, u, f, f, 400, 400}},
		// Only the ingest token may send telemetry.
		{"POST", "/v1/telemetry/batches", "{", [7]int{u, u, 400, u, u, u, u}},
	} {
		for i, c := range callers {
			if rec := c.c.do(row.method, row.path, row.body); rec.Code != row.want[i] {
				t.Errorf("%s: %s %s = %d, want %d", c.name, row.method, row.path, rec.Code, row.want[i])
			}
		}
	}
}

func TestSessionCookie(t *testing.T) {
	auth := NewAuth(viewTok, adminTok, "secret", true)
	now := time.Now()
	auth.now = func() time.Time { return now }
	c := caller{h: quietServer(auth).Routes(), headers: map[string]string{"X-Forwarded-Proto": "https"}}
	role := func(c caller) string {
		var s SessionResponse
		_ = json.NewDecoder(c.do("GET", "/v1/session", "").Body).Decode(&s)
		return s.Role
	}

	in := c.signIn(t, viewTok)
	ck := in.cookies[0]
	if !ck.HttpOnly || !ck.Secure || ck.SameSite != http.SameSiteStrictMode {
		t.Errorf("cookie = %+v, want HttpOnly, Secure and SameSite=Strict", ck)
	}
	if strings.Contains(ck.Value, viewTok) {
		t.Error("the cookie contains the token")
	}
	if got := role(in); got != "viewer" {
		t.Errorf("role = %s", got)
	}

	forged := in
	forged.cookies = []*http.Cookie{{Name: ck.Name, Value: strings.Replace(ck.Value, "viewer", "admin", 1)}}
	if got := role(forged); got != "none" {
		t.Errorf("a viewer cookie rewritten to admin gives role %s", got)
	}

	// The same key with a new dashboard token: old sessions stop working.
	rotated := NewAuth("new-view-token", adminTok, "secret", true)
	if got := rotated.verify(ck.Value); got != RoleNone {
		t.Errorf("session survived a token change with role %s", got)
	}

	now = now.Add(SessionTTL)
	if got := role(in); got != "none" {
		t.Errorf("expired session has role %s", got)
	}

	out := c.do("DELETE", "/v1/session", "")
	if got := out.Result().Cookies(); len(got) != 1 || got[0].MaxAge >= 0 {
		t.Errorf("sign out cookies = %+v", got)
	}
}

func TestSignInIsRateLimitedPerClient(t *testing.T) {
	auth := NewAuth(viewTok, adminTok, "", true)
	now := time.Now()
	auth.now = func() time.Time { return now }
	h := quietServer(auth).Routes()
	try := func(forwarded, token string) int {
		c := caller{h: h, headers: map[string]string{"X-Forwarded-For": forwarded}}
		return c.do("POST", "/v1/session", `{"token":"`+token+`"}`).Code
	}
	for range maxSignInFailures {
		if code := try("203.0.113.5", "guess"); code != 401 {
			t.Fatalf("wrong token = %d", code)
		}
	}
	if code := try("203.0.113.5", viewTok); code != 429 {
		t.Errorf("after %d failures = %d, want 429", maxSignInFailures, code)
	}
	// Making up earlier hops does not get a client a fresh allowance.
	if code := try("198.51.100.1, 203.0.113.5", viewTok); code != 429 {
		t.Errorf("spoofed hop = %d, want 429", code)
	}
	if code := try("203.0.113.9", viewTok); code != 200 {
		t.Errorf("another client = %d, want 200", code)
	}
	now = now.Add(signInWindow)
	if code := try("203.0.113.5", viewTok); code != 200 {
		t.Errorf("after the window = %d, want 200", code)
	}
}

func TestCrossOriginActionsAreRefused(t *testing.T) {
	c := caller{h: quietServer(NewAuth(viewTok, adminTok, "", false)).Routes()}
	c.headers = map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "https://evil.example"}
	if rec := c.do("POST", "/v1/session", `{"token":"`+viewTok+`"}`); rec.Code != 403 {
		t.Errorf("cross-site sign-in = %d, want 403", rec.Code)
	}
	c.headers = map[string]string{"Sec-Fetch-Site": "same-origin"}
	if rec := c.do("POST", "/v1/session", `{"token":"`+viewTok+`"}`); rec.Code != 200 {
		t.Errorf("same-origin sign-in = %d, want 200", rec.Code)
	}
}

// Without a dashboard token (local development) reads are open, but the
// actions still need the admin token.
func TestOpenReadsStillGuardActions(t *testing.T) {
	pool := testdb.New(t)
	h := NewServer(pool, slog.New(slog.NewTextHandler(io.Discard, nil)), "test").WithDeps(Deps{
		Store: storage.New(pool), Scenarios: &scenarios.Controller{Pool: pool}, Auth: NewAuth("", adminTok, "", false),
	}).Routes()
	c := caller{h: h}
	if rec := c.do("GET", "/v1/services", ""); rec.Code != 200 {
		t.Errorf("read = %d", rec.Code)
	}
	if rec := c.do("POST", "/v1/demo/reset", ""); rec.Code != 401 {
		t.Errorf("action = %d, want 401", rec.Code)
	}
	if rec := c.do("POST", "/v1/session", `{"token":""}`); rec.Code != 401 {
		t.Errorf("empty token sign-in = %d, want 401", rec.Code)
	}
}
