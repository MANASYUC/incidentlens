package incidents

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/MANASYUC/incidentlens/internal/testdb"
)

func addWindow(t *testing.T, pool *pgxpool.Pool, svc int32, start time.Time, req, errs int, p95 float64) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `
		INSERT INTO metric_windows (service_id, window_start, request_count, error_count, p50_ms, p95_ms)
		VALUES ($1, $2, $3, $4, $5, $5)`, svc, start, req, errs, p95)
	if err != nil {
		t.Fatal(err)
	}
}

func TestDetectorOpensUpdatesAndResolvesOneIncident(t *testing.T) {
	pool := testdb.New(t)
	ctx := context.Background()
	var svc int32
	if err := pool.QueryRow(ctx, `INSERT INTO services (name) VALUES ('payment') RETURNING service_id`).Scan(&svc); err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	now := t0
	d := &Detector{Pool: pool, Rules: DefaultRules(), Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: func() time.Time { return now }}

	// 2 healthy, 4 unhealthy (errors), 3 healthy windows, evaluated as time passes.
	plan := []int{0, 0, 40, 40, 40, 40, 0, 0, 0}
	for i, errs := range plan {
		w := t0.Add(time.Duration(i) * 30 * time.Second)
		addWindow(t, pool, svc, w, 100, errs, 50)
		now = w.Add(30*time.Second + Grace + time.Second)
		if err := d.EvaluateAll(ctx); err != nil {
			t.Fatal(err)
		}
		// Re-running the same pass must not judge any window twice.
		if err := d.EvaluateAll(ctx); err != nil {
			t.Fatal(err)
		}
	}

	var n int
	var status string
	var peak float64
	if err := pool.QueryRow(ctx, `SELECT count(*), max(status), max(peak_error_rate) FROM incidents`).Scan(&n, &status, &peak); err != nil {
		t.Fatal(err)
	}
	if n != 1 || status != "resolved" || peak != 0.4 {
		t.Fatalf("incidents=%d status=%s peak=%v, want 1 resolved 0.4", n, status, peak)
	}
	// The incident starts at the first unhealthy window (index 2), not the
	// window that crossed the open threshold (index 3).
	var first time.Time
	_ = pool.QueryRow(ctx, `SELECT first_window FROM incidents`).Scan(&first)
	if want := t0.Add(60 * time.Second); !first.Equal(want) {
		t.Errorf("first_window = %s, want %s", first.UTC(), want)
	}
	rows, _ := pool.Query(ctx, `SELECT kind FROM incident_events ORDER BY recorded_at, event_id`)
	var kinds []string
	for rows.Next() {
		var k string
		_ = rows.Scan(&k)
		kinds = append(kinds, k)
	}
	want := "opened unhealthy unhealthy recovering resolved"
	if got := join(kinds); got != want {
		t.Errorf("events = %q, want %q", got, want)
	}

	// Silence: no new windows for longer than StaleAfter → no_data, not healthy.
	now = now.Add(5 * time.Minute)
	if err := d.EvaluateAll(ctx); err != nil {
		t.Fatal(err)
	}
	var state string
	_ = pool.QueryRow(ctx, `SELECT state FROM service_health WHERE service_id = $1`, svc).Scan(&state)
	if state != "no_data" {
		t.Errorf("state = %q, want no_data", state)
	}
}

func join(s []string) string {
	out := ""
	for i, x := range s {
		if i > 0 {
			out += " "
		}
		out += x
	}
	return out
}
