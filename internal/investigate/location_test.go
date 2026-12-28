package investigate

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/MANASYUC/incidentlens/internal/incidents"
	"github.com/MANASYUC/incidentlens/internal/testdb"
)

// scene is a checkout incident at t0, one minute long, to fill with spans.
type scene struct {
	t        *testing.T
	pool     *pgxpool.Pool
	t0       time.Time
	ids      map[string]int32
	incident int64
}

func newScene(t *testing.T, kind string) *scene {
	s := &scene{t: t, pool: testdb.New(t), t0: time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC), ids: map[string]int32{}}
	for _, n := range []string{"checkout", "payment"} {
		var id int32
		if err := s.pool.QueryRow(context.Background(), `INSERT INTO services (name) VALUES ($1) RETURNING service_id`, n).Scan(&id); err != nil {
			t.Fatal(err)
		}
		s.ids[n] = id
	}
	for i := -5; i < 0; i++ {
		s.exec(`INSERT INTO metric_windows (service_id, window_start, request_count, error_count, p95_ms) VALUES ($1, $2, 60, 0, 2)`,
			s.ids["checkout"], s.t0.Add(time.Duration(i)*30*time.Second))
	}
	if err := s.pool.QueryRow(context.Background(), `
		INSERT INTO incidents (fingerprint, service_id, kind, status, title, opened_at, updated_at, first_window, last_window)
		VALUES ('test:checkout', $1, $2, 'open', 'x', $3, $3, $3, $4) RETURNING incident_id`,
		s.ids["checkout"], kind, s.t0, s.t0.Add(30*time.Second)).Scan(&s.incident); err != nil {
		t.Fatal(err)
	}
	return s
}

func (s *scene) exec(sql string, args ...any) {
	s.t.Helper()
	if _, err := s.pool.Exec(context.Background(), sql, args...); err != nil {
		s.t.Fatal(err)
	}
}

func (s *scene) span(trace int, id, parent, svc, kind, status, peer string, at time.Duration) {
	s.t.Helper()
	s.exec(`INSERT INTO spans (trace_id, span_id, parent_span_id, service_id, operation, kind, start_time, end_time, status, peer_service)
		VALUES ($1, $2, nullif($3, ''), $4, $5, $6, $7, $8, $9, nullif($10, ''))`,
		fmt.Sprintf("trace%03d", trace), id, parent, s.ids[svc], kind+" "+id, kind, s.t0.Add(at), s.t0.Add(at+5*time.Millisecond), status, peer)
}

func (s *scene) report() (*Evidence, Report) {
	s.t.Helper()
	e, err := NewCollector(s.pool, incidents.DefaultRules()).Collect(context.Background(), s.incident)
	if err != nil {
		s.t.Fatal(err)
	}
	r := Deterministic(e)
	if ps := Validate(r, e); len(ps) != 0 {
		s.t.Errorf("report fails validation: %v", ps)
	}
	if ps := CheckNumbers(r, e); len(ps) != 0 {
		s.t.Errorf("report has unsupported numbers: %v", ps)
	}
	return e, r
}

// Wrapping work in custom spans is normal. The failing call then sits below
// them, and it is still the call that failed.
func TestFailingCallInsideInternalSpansIsBlamed(t *testing.T) {
	s := newScene(t, "health")
	for i := range 25 {
		at := time.Duration(i) * time.Second
		s.span(i, "a", "", "checkout", "server", "error", "", at)
		s.span(i, "m1", "a", "checkout", "internal", "error", "", at)
		s.span(i, "m2", "m1", "checkout", "internal", "error", "", at)
		s.span(i, "ok", "m1", "checkout", "client", "ok", "stock-db", at)
		s.span(i, "b", "m2", "checkout", "client", "error", "10.0.0.7", at)
		s.span(i, "c", "b", "payment", "server", "error", "", at)
		// Payment's own failing call is payment's business, not checkout's.
		s.span(i, "d", "c", "payment", "client", "error", "demo-db", at)
	}
	e, r := s.report()
	if len(e.Causes) != 1 || e.Causes[0].Dependency != "payment" || !e.Causes[0].Instrumented || e.Causes[0].Count != 25 {
		t.Fatalf("causes = %+v, want 25 failed calls to payment", e.Causes)
	}
	if got := e.Causes[0].Examples[0].CallID; got != "span:trace000:b" {
		t.Errorf("cited call = %q", got)
	}
	if !strings.Contains(r.Summary, "come from payment (high confidence)") {
		t.Errorf("summary = %q", r.Summary)
	}
}

// If the spans in between were lost, the report must not be sure that the
// service itself is at fault.
func TestMissingSpansLowerConfidence(t *testing.T) {
	s := newScene(t, "health")
	for i := range 25 {
		at := time.Duration(i) * time.Second
		s.span(i, "a", "", "checkout", "server", "error", "", at)
		s.span(i, "b", "lost", "checkout", "client", "error", "payment", at)
	}
	e, r := s.report()
	if len(e.Causes) != 1 || e.Causes[0].Where != "self" || e.Causes[0].Broken != 25 {
		t.Fatalf("causes = %+v", e.Causes)
	}
	if r.Hypotheses[0].Confidence != Low || !strings.Contains(r.Hypotheses[0].Reasoning, "spans missing") {
		t.Errorf("hypothesis = %+v, want low confidence and why", r.Hypotheses[0])
	}
	if !slices.ContainsFunc(r.Limitations, func(l string) bool { return strings.Contains(l, "may be hidden") }) {
		t.Errorf("limitations = %q", r.Limitations)
	}
}

func TestFailingCallWithoutANameIsNotBlamedOnTheCaller(t *testing.T) {
	s := newScene(t, "health")
	for i := range 25 {
		at := time.Duration(i) * time.Second
		s.span(i, "a", "", "checkout", "server", "error", "", at)
		s.span(i, "b", "a", "checkout", "client", "error", "", at)
	}
	_, r := s.report()
	if !strings.Contains(r.Summary, "come from an unnamed service") {
		t.Errorf("summary = %q", r.Summary)
	}
}

// The callers of a silent service are the witnesses.
func TestSilentServiceReport(t *testing.T) {
	for _, c := range []struct {
		name, status, want string
		calls              int
	}{
		{"callers fail", "error", "checkout most likely stopped or cannot be reached (high confidence): 100%", 25},
		{"callers succeed", "ok", "only its telemetry stopped (high confidence): 100%", 25},
		{"nobody calls it", "", "does not show whether the service is down", 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newScene(t, "silence")
			// While it still reported, payment reached it under another name.
			s.exec(`INSERT INTO metric_windows (service_id, window_start, request_count, error_count, p95_ms) VALUES ($1, $2, 60, 0, 2)`, s.ids["checkout"], s.t0.Add(30*time.Second))
			s.span(900, "p", "", "payment", "client", "ok", "checkout.internal:8080", 31*time.Second)
			s.span(900, "q", "p", "checkout", "server", "ok", "", 31*time.Second)
			for i := range c.calls {
				s.span(i, "p", "", "payment", "client", c.status, "checkout.internal:8080", time.Duration(61+i)*time.Second)
			}
			e, r := s.report()
			if e.Silence == nil || e.Silence.CallsSince != c.calls {
				t.Fatalf("silence = %+v", e.Silence)
			}
			if !strings.Contains(r.Summary, c.want) {
				t.Errorf("summary = %q, want %q", r.Summary, c.want)
			}
		})
	}
}

// Calls made after the service came back say nothing about the silence.
func TestSilenceEndsWhenTheServiceIsBack(t *testing.T) {
	s := newScene(t, "silence")
	window := `INSERT INTO metric_windows (service_id, window_start, request_count, error_count, p95_ms) VALUES ($1, $2, 60, 0, 2)`
	s.exec(window, s.ids["checkout"], s.t0.Add(30*time.Second))
	for i := range 25 { // refused while it was down
		s.span(i, "p", "", "payment", "client", "error", "checkout", time.Duration(61+i)*time.Second)
	}
	s.exec(window, s.ids["checkout"], s.t0.Add(120*time.Second))
	for i := range 25 { // answered again
		s.span(100+i, "p", "", "payment", "client", "ok", "checkout", time.Duration(121+i)*time.Second)
	}
	e, r := s.report()
	if e.Silence.CallsSince != 25 || e.Silence.FailedSince != 25 {
		t.Errorf("silence = %+v", e.Silence)
	}
	if !strings.Contains(r.Summary, "(high confidence): 100% of the calls") {
		t.Errorf("summary = %q", r.Summary)
	}
}
