package alerts

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/MANASYUC/incidentlens/internal/incidents"
	"github.com/MANASYUC/incidentlens/internal/investigate"
	"github.com/MANASYUC/incidentlens/internal/testdb"
)

type received struct {
	ID, Type string
	Incident float64
}

// receiver is somebody else's web server.
type receiver struct {
	*httptest.Server
	mu    sync.Mutex
	got   []received
	reply http.HandlerFunc // nil answers 200
}

func newReceiver(t *testing.T) *receiver {
	r := &receiver{}
	r.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		b, _ := io.ReadAll(req.Body)
		var m struct {
			Type string `json:"type"`
			Data struct {
				IncidentID float64 `json:"incident_id"`
			} `json:"data"`
		}
		_ = json.Unmarshal(b, &m)
		r.mu.Lock()
		r.got = append(r.got, received{req.Header.Get("webhook-id"), m.Type, m.Data.IncidentID})
		reply := r.reply
		r.mu.Unlock()
		if reply != nil {
			reply(w, req)
		}
	}))
	t.Cleanup(r.Close)
	return r
}

func (r *receiver) types() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var s []string
	for _, m := range r.got {
		s = append(s, m.Type)
	}
	return strings.Join(s, " ")
}

type fixture struct {
	t    *testing.T
	pool *pgxpool.Pool
}

func (f *fixture) exec(sql string, args ...any) {
	f.t.Helper()
	if _, err := f.pool.Exec(context.Background(), sql, args...); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) incident(service string) (id int64) {
	f.t.Helper()
	f.exec(`INSERT INTO services (name) VALUES ($1) ON CONFLICT DO NOTHING`, service)
	if err := f.pool.QueryRow(context.Background(), `
		INSERT INTO incidents (fingerprint, service_id, kind, status, title, opened_at, updated_at, first_window, last_window, peak_error_rate)
		SELECT $1 || random(), service_id, 'health', 'open', $1 || ' degraded', now(), now(), now() - interval '1 minute', now() - interval '30 seconds', 0.4
		FROM services WHERE name = $1 RETURNING incident_id`, service).Scan(&id); err != nil {
		f.t.Fatal(err)
	}
	return id
}

func (f *fixture) event(incident int64, kind string) {
	f.t.Helper()
	f.exec(`INSERT INTO incident_events (incident_id, recorded_at, kind, message) VALUES ($1, now(), $2, 'x')`, incident, kind)
}

func (f *fixture) runner(urls string) *Runner {
	f.t.Helper()
	ts, err := ParseTargets(urls, "")
	if err != nil {
		f.t.Fatal(err)
	}
	r := &Runner{Pool: f.pool, Targets: ts, Collector: investigate.NewCollector(f.pool, incidents.DefaultRules()),
		DashboardURL: "https://lens.example.com", Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if err := r.Register(context.Background()); err != nil {
		f.t.Fatal(err)
	}
	return r
}

// pass does what the worker does every few seconds.
func (f *fixture) pass(r *Runner) {
	f.t.Helper()
	for _, x := range r.Targets {
		if err := r.pass(context.Background(), x); err != nil {
			f.t.Fatal(err)
		}
	}
}

// due makes every waiting retry due now.
func (f *fixture) due() { f.exec(`UPDATE alerts SET available_at = now() WHERE state = 'pending'`) }

func (f *fixture) states() string {
	f.t.Helper()
	var s string
	if err := f.pool.QueryRow(context.Background(),
		`SELECT coalesce(string_agg(kind || ':' || state || ':' || attempts, ' ' ORDER BY alert_id), '') FROM alerts`).Scan(&s); err != nil {
		f.t.Fatal(err)
	}
	return s
}

func TestAlertsWhenAnIncidentOpensAndEnds(t *testing.T) {
	f := &fixture{t, testdb.New(t)}
	a, b := newReceiver(t), newReceiver(t)
	old := f.incident("ledger")
	f.event(old, "opened")
	r := f.runner(a.URL + "/a," + b.URL + "/b")
	f.pass(r)
	if a.types() != "" {
		t.Fatalf("a new address was told about the past: %s", a.types())
	}

	id := f.incident("payment")
	for _, k := range []string{"opened", "unhealthy", "recovering", "reopened", "recovering"} {
		f.event(id, k)
	}
	f.pass(r)
	f.pass(r)
	if a.types() != "incident.opened" || b.types() != "incident.opened" {
		t.Fatalf("got %q and %q, want one message at each address", a.types(), b.types())
	}
	if a.got[0].Incident != float64(id) {
		t.Errorf("message = %+v", a.got[0])
	}
	f.exec(`UPDATE incidents SET status = 'resolved', resolved_at = now() WHERE incident_id = $1`, id)
	f.event(id, "resolved")
	f.pass(f.runner(a.URL + "/a")) // after a restart, with one address taken away
	if a.types() != "incident.opened incident.resolved" || b.types() != "incident.opened" {
		t.Errorf("got %q and %q", a.types(), b.types())
	}

	// Set again later, the second address hears only what happens from then on.
	r = f.runner(a.URL + "/a," + b.URL + "/b")
	f.pass(r)
	if b.types() != "incident.opened" {
		t.Errorf("a returning address got %q", b.types())
	}
	f.event(f.incident("inventory"), "opened")
	f.pass(r)
	if b.types() != "incident.opened incident.opened" {
		t.Errorf("a returning address got %q", b.types())
	}
}

func TestRetriesInOrderWithTheSameID(t *testing.T) {
	f := &fixture{t, testdb.New(t)}
	a := newReceiver(t)
	a.reply = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(502) }
	r := f.runner(a.URL)
	id := f.incident("payment")
	f.event(id, "opened")
	f.pass(r)
	f.event(id, "resolved")
	f.pass(r) // not due yet
	if s := f.states(); s != "opened:pending:1 resolved:pending:0" {
		t.Fatalf("states = %s: the end must wait for the beginning", s)
	}
	a.reply = nil
	f.due()
	f.pass(r)
	if a.types() != "incident.opened incident.opened incident.resolved" || a.got[0].ID != a.got[1].ID || a.got[1].ID == a.got[2].ID || a.got[0].ID == "" {
		t.Errorf("got %+v", a.got)
	}
	if s := f.states(); s != "opened:sent:2 resolved:sent:1" {
		t.Errorf("states = %s", s)
	}
}

func TestGivesUpWhenItCannotWork(t *testing.T) {
	f := &fixture{t, testdb.New(t)}
	a := newReceiver(t)
	r := f.runner(a.URL + "/hook/private-part")
	try := func(reply http.HandlerFunc, want, wantErr string) {
		t.Helper()
		f.exec(`TRUNCATE alerts`)
		a.reply = reply
		f.event(f.incident("payment"), "opened")
		for range maxAttempts + 2 {
			f.pass(r)
			f.due()
		}
		var state string
		var msg *string
		if err := f.pool.QueryRow(context.Background(), `SELECT state || ':' || attempts, error FROM alerts ORDER BY alert_id DESC LIMIT 1`).Scan(&state, &msg); err != nil {
			t.Fatal(err)
		}
		if msg == nil || state != want || !strings.Contains(*msg, wantErr) || strings.Contains(*msg, "private-part") {
			t.Errorf("%s: %v, want %s: %s", state, *msg, want, wantErr)
		}
		f.exec(`UPDATE alert_targets SET after_event_id = (SELECT max(event_id) FROM incident_events)`)
	}
	try(func(w http.ResponseWriter, req *http.Request) { http.Error(w, "Cannot POST "+req.URL.Path, 404) }, "failed:1", "it answered HTTP 404")
	try(func(w http.ResponseWriter, req *http.Request) { http.Redirect(w, req, "/elsewhere", 302) }, "failed:1", "HTTP 302")
	try(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }, fmt.Sprintf("failed:%d", maxAttempts), "HTTP 500")
	a.Close()
	try(nil, fmt.Sprintf("failed:%d", maxAttempts), "refused")
}

func TestWaitsAsLongAsItIsAsked(t *testing.T) {
	f := &fixture{t, testdb.New(t)}
	a := newReceiver(t)
	a.reply = func(w http.ResponseWriter, _ *http.Request) { w.Header().Set("Retry-After", "300"); w.WriteHeader(429) }
	r := f.runner(a.URL)
	f.event(f.incident("payment"), "opened")
	f.pass(r)
	var wait float64
	if err := f.pool.QueryRow(context.Background(), `SELECT extract(epoch FROM available_at - now()) FROM alerts`).Scan(&wait); err != nil {
		t.Fatal(err)
	}
	if wait < 290 || wait > 310 {
		t.Errorf("next attempt in %.0f s, want the 300 s it was asked for", wait)
	}
}

func TestOnlyTheChosenEnvironments(t *testing.T) {
	f := &fixture{t, testdb.New(t)}
	a := newReceiver(t)
	r := f.runner(a.URL)
	r.Environments = []string{"production"}
	f.event(f.incident("payment@staging"), "opened")
	want := f.incident("payment")
	f.event(want, "opened")
	f.pass(r)
	if len(a.got) != 1 || a.got[0].Incident != float64(want) {
		t.Errorf("got %+v, want only production's incident %d", a.got, want)
	}
}

// A worker that died after claiming an alert must not swallow it, and two
// workers must not both send it.
func TestLease(t *testing.T) {
	f := &fixture{t, testdb.New(t)}
	a := newReceiver(t)
	r := f.runner(a.URL)
	f.event(f.incident("payment"), "opened")
	f.exec(`INSERT INTO alerts (target_id, kind, event_id, incident_id, lease_token, lease_expires_at)
		SELECT $1, 'opened', event_id, incident_id, gen_random_uuid(), now() + interval '1 minute' FROM incident_events`, r.Targets[0].ID)
	f.pass(r)
	if a.types() != "" {
		t.Fatal("sent an alert that another worker holds")
	}
	f.exec(`UPDATE alerts SET lease_expires_at = now() - interval '1 second'`)
	f.pass(r)
	if a.types() != "incident.opened" {
		t.Errorf("got %q after the lease ran out", a.types())
	}
}

func TestTestMessage(t *testing.T) {
	f := &fixture{t, testdb.New(t)}
	a := newReceiver(t)
	s := NewStore(f.pool)
	ctx := context.Background()
	if n, err := s.SendTest(ctx); err != nil || n != 0 {
		t.Fatalf("with no address: %d, %v", n, err)
	}
	r := f.runner(a.URL)
	for range 3 { // an impatient person
		if _, err := s.SendTest(ctx); err != nil {
			t.Fatal(err)
		}
	}
	f.pass(r)
	if a.types() != "test" {
		t.Errorf("got %q, want one test message", a.types())
	}
	list, err := s.List(ctx, 0, 10)
	if err != nil || len(list) != 1 || list[0].Kind != "test" || list[0].State != "sent" || list[0].SentAt == nil || time.Since(*list[0].SentAt) > time.Minute || list[0].Target.Host != "127.0.0.1" {
		t.Errorf("list = %+v, %v", list, err)
	}
	ts, err := s.Targets(ctx)
	if err != nil || len(ts) != 1 || ts[0].Kind != "webhook" {
		t.Errorf("targets = %+v, %v", ts, err)
	}
}
