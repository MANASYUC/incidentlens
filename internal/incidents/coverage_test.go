package incidents

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/MANASYUC/incidentlens/internal/storage"
	"github.com/MANASYUC/incidentlens/internal/testdb"
)

// world runs a detector over spans as they would arrive: a span is stored
// when it ends, and the detector passes every 15 seconds.
type world struct {
	t     *testing.T
	pool  *pgxpool.Pool
	store *storage.Store
	d     *Detector
	t0    time.Time
	now   time.Time
	svc   map[string]int32
	n     int
	queue []spanAt
}

type spanAt struct {
	svc    string
	start  time.Time
	took   time.Duration
	failed bool
}

func newWorld(t *testing.T) *world {
	w := &world{t: t, pool: testdb.New(t), t0: time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC), svc: map[string]int32{}}
	w.store, w.now = storage.New(w.pool), w.t0
	w.d = &Detector{Pool: w.pool, Rules: DefaultRules(), Environment: "test",
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: func() time.Time { return w.now }}
	return w
}

func (w *world) exec(sql string, args ...any) {
	w.t.Helper()
	if _, err := w.pool.Exec(context.Background(), sql, args...); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) one(dest any, sql string, args ...any) {
	w.t.Helper()
	if err := w.pool.QueryRow(context.Background(), sql, args...).Scan(dest); err != nil {
		w.t.Fatalf("%s: %v", sql, err)
	}
}

// traffic sends per requests in every 30-second window from the given minute
// on, for the given number of minutes. The first bad of them fail after took.
func (w *world) traffic(svc string, from, minutes float64, per, bad int, took time.Duration) {
	if _, ok := w.svc[svc]; !ok {
		var id int32
		w.one(&id, `INSERT INTO services (name) VALUES ($1) RETURNING service_id`, svc)
		w.svc[svc] = id
	}
	start := w.t0.Add(time.Duration(from * float64(time.Minute)))
	for k := 0; k < int(minutes*2); k++ {
		for i := 0; i < per; i++ {
			sp := spanAt{svc: svc, start: start.Add(time.Duration(k)*30*time.Second + time.Duration(i)*30*time.Second/time.Duration(per)), took: 20 * time.Millisecond}
			if i < bad {
				sp.took, sp.failed = took, true
			}
			w.queue = append(w.queue, sp)
		}
	}
}

// until runs the clock to the given minute.
func (w *world) until(minute float64) {
	w.t.Helper()
	ctx := context.Background()
	for end := w.t0.Add(time.Duration(minute * float64(time.Minute))); w.now.Before(end); {
		w.now = w.now.Add(15 * time.Second)
		var later []spanAt
		stale := map[string]bool{}
		for _, sp := range w.queue {
			if sp.start.Add(sp.took).After(w.now) {
				later = append(later, sp)
				continue
			}
			w.n++
			status := "ok"
			if sp.failed {
				status = "error"
			}
			w.exec(`INSERT INTO spans (trace_id, span_id, service_id, operation, kind, start_time, end_time, status)
				VALUES ($1, 's', $2, 'GET /', 'server', $3, $4, $5)`, fmt.Sprintf("%032d", w.n), w.svc[sp.svc], sp.start, sp.start.Add(sp.took), status)
			key := sp.svc + sp.start.Truncate(storage.WindowSize).String()
			if !stale[key] {
				stale[key] = true
				w.exec(`INSERT INTO stale_windows (service_id, window_start) VALUES ($1, $2)`, w.svc[sp.svc], sp.start.Truncate(storage.WindowSize))
			}
		}
		w.queue = later
		if _, err := w.store.RecomputeMetrics(ctx); err != nil {
			w.t.Fatal(err)
		}
		if err := w.d.EvaluateAll(ctx); err != nil {
			w.t.Fatal(err)
		}
	}
}

func (w *world) state(svc string) string {
	w.t.Helper()
	var s string
	w.one(&s, `SELECT state FROM service_health WHERE service_id = $1`, w.svc[svc])
	return s
}

// incidents lists every incident as "title status: event event …".
func (w *world) incidents() string {
	w.t.Helper()
	rows, err := w.pool.Query(context.Background(), `
		SELECT i.title || ' ' || i.status || ': ' || (SELECT string_agg(kind, ' ' ORDER BY event_id) FROM incident_events e WHERE e.incident_id = i.incident_id)
		FROM incidents i ORDER BY incident_id`)
	if err != nil {
		w.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			w.t.Fatal(err)
		}
		out = append(out, s)
	}
	return strings.Join(out, "; ")
}

func (w *world) want(when, incidents string) {
	w.t.Helper()
	if got := w.incidents(); got != incidents {
		w.t.Errorf("%s: incidents = %q, want %q", when, got, incidents)
	}
}

// Five requests per window is below the minimum to judge one window, but a
// service failing all of them is down, not healthy.
func TestQuietServiceFailingEverythingOpensAnIncident(t *testing.T) {
	w := newWorld(t)
	w.traffic("billing", 0, 4, 5, 5, 20*time.Millisecond)
	w.traffic("billing", 4, 6, 5, 0, 0)
	w.until(2.5)
	w.want("while failing", "billing degraded open: opened unhealthy")
	if s := w.state("billing"); s != "degraded" {
		t.Errorf("state = %s, want degraded", s)
	}
	var first time.Time
	w.one(&first, `SELECT first_window FROM incidents`)
	if !first.Equal(w.t0) {
		t.Errorf("first_window = %s, want the first failing window %s", first.UTC(), w.t0)
	}
	w.until(9)
	if got := w.incidents(); !strings.HasPrefix(got, "billing degraded resolved") || strings.Contains(got, "reopened") {
		t.Errorf("after recovery: %q, want one resolved incident that never reopened", got)
	}
}

// Too few requests even over five minutes: say so, rather than "healthy".
func TestAlmostNoTrafficIsNotCalledHealthy(t *testing.T) {
	w := newWorld(t)
	for m := 0.0; m < 6; m += 3 {
		w.traffic("cron", m, 0.5, 2, 2, 20*time.Millisecond)
	}
	w.until(4.5)
	w.want("two failures now and then", "")
	if s := w.state("cron"); s != "low_traffic" {
		t.Errorf("state = %s, want low_traffic", s)
	}
	var reason string
	w.one(&reason, `SELECT reason FROM service_health WHERE service_id = $1`, w.svc["cron"])
	if !strings.Contains(reason, "only 4 requests") || !strings.Contains(reason, "4 failed") {
		t.Errorf("reason = %q", reason)
	}
}

// A dependency hangs, so a fifth of the requests fail only after 60 seconds.
// When their windows are first judged, only the quick ones have arrived.
func TestRequestsThatHangAreJudgedWhenTheyFinish(t *testing.T) {
	w := newWorld(t)
	w.traffic("checkout", 0, 3, 100, 0, 0)
	w.traffic("checkout", 3, 6, 100, 20, time.Minute)
	w.traffic("checkout", 9, 6, 100, 0, 0)
	w.until(8)
	got := w.incidents()
	if !strings.HasPrefix(got, "checkout degraded open: opened") {
		t.Fatalf("while hanging: incidents = %q, want one open", got)
	}
	// It must not flap between recovering and open while the hang lasts.
	if n := strings.Count(got, "reopened"); n > 1 {
		t.Errorf("reopened %d times: %q", n, got)
	}
	var first time.Time
	w.one(&first, `SELECT first_window FROM incidents`)
	if want := w.t0.Add(3 * time.Minute); !first.Equal(want) {
		t.Errorf("first_window = %s, want %s", first.UTC(), want)
	}
	w.until(15)
	if got := w.incidents(); strings.Contains(got, ";") || !strings.HasPrefix(got, "checkout degraded resolved") {
		t.Errorf("after recovery: %q, want that one incident resolved", got)
	}
}

// Late requests that change nothing about a verdict add nothing to the story.
func TestRejudgingRepeatsNoEvents(t *testing.T) {
	w := newWorld(t)
	w.traffic("checkout", 0, 2, 100, 0, 0)
	w.traffic("checkout", 2, 2, 100, 50, 20*time.Millisecond)
	w.traffic("checkout", 4, 3, 100, 0, 0)
	w.until(7)
	before := w.incidents()
	if before != "checkout degraded resolved: opened unhealthy unhealthy recovering resolved" {
		t.Fatalf("incidents = %q", before)
	}
	w.exec(`UPDATE metric_windows SET updated_at = now() + interval '1 second'`)
	w.until(7.5)
	w.want("after touching every window", before)
}

func TestServiceThatStopsReportingOpensAnIncident(t *testing.T) {
	w := newWorld(t)
	w.traffic("payment", 0, 8, 60, 0, 0)
	w.until(9.75)
	w.want("a short pause", "")
	w.until(12)
	w.want("silent for minutes", "payment stopped reporting open: opened")
	var msg string
	w.one(&msg, `SELECT message FROM incident_events`)
	if msg != "no requests for 2 minutes, where about 192 were expected" {
		t.Errorf("message = %q", msg)
	}
	w.traffic("payment", 12, 4, 60, 0, 0)
	w.until(16)
	w.want("back again", "payment stopped reporting resolved: opened recovering resolved")
}

func TestSilenceNeedsSteadyTrafficAndSomeoneListening(t *testing.T) {
	t.Run("a one-off burst", func(t *testing.T) {
		w := newWorld(t)
		w.traffic("smoke-test", 0, 1, 200, 0, 0)
		w.until(20)
		w.want("after a burst", "")
	})
	t.Run("a quiet service gets longer", func(t *testing.T) {
		w := newWorld(t)
		w.traffic("admin", 0, 10, 2, 0, 0) // 2 requests per 30 s
		w.until(14)
		w.want("four quiet minutes", "")
		w.until(16)
		w.want("over five", "admin stopped reporting open: opened")
	})
	t.Run("the laptop slept", func(t *testing.T) {
		w := newWorld(t)
		w.traffic("payment", 0, 8, 60, 0, 0)
		w.until(8)
		w.now = w.now.Add(9 * time.Hour)
		w.traffic("payment", 9*60+8.5, 5, 60, 0, 0)
		w.until(9*60 + 13)
		w.want("after waking up", "")
	})
	t.Run("telemetry is still queued", func(t *testing.T) {
		w := newWorld(t)
		w.traffic("payment", 0, 8, 60, 0, 0)
		w.exec(`INSERT INTO telemetry_jobs (batch_id, item_count, created_at) VALUES ('waiting', 1, now() - interval '5 minutes')`)
		w.until(14)
		w.want("with a backlog", "")
	})
}

// A service that fails and then dies keeps one incident, which a person can
// close. Closing it is not answered with a new one about the same silence.
func TestFailingServiceThatDiesCanBeClosedByHand(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.traffic("payment", 0, 6, 60, 0, 0)
	w.traffic("payment", 6, 2, 60, 40, 20*time.Millisecond)
	w.until(14)
	w.want("dead", "payment degraded open: opened unhealthy unhealthy silent")

	s := NewStore(w.pool)
	var id int64
	w.one(&id, `SELECT incident_id FROM incidents`)
	if err := s.Close(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(ctx, id); !errors.Is(err, ErrNotActive) {
		t.Errorf("closing twice: %v, want ErrNotActive", err)
	}
	if err := s.Close(ctx, id+1); !errors.Is(err, ErrNotFound) {
		t.Errorf("closing an unknown incident: %v, want ErrNotFound", err)
	}
	w.until(18)
	w.want("after closing", "payment degraded resolved: opened unhealthy unhealthy silent closed")

	// If it comes back still broken, that is a new incident.
	w.traffic("payment", 18, 2, 60, 40, 20*time.Millisecond)
	w.until(20)
	if got := w.incidents(); !strings.Contains(got, "; payment degraded open: opened") {
		t.Errorf("still failing: %q, want a second incident", got)
	}
}
