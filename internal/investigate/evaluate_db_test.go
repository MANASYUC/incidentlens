package investigate

import (
	"context"
	"testing"
	"time"

	"github.com/MANASYUC/incidentlens/internal/incidents"
	"github.com/MANASYUC/incidentlens/internal/testdb"
)

func TestEvaluateGradesOnlySingleCauseIncidents(t *testing.T) {
	pool := testdb.New(t)
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	t0 := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	exec(`INSERT INTO services (service_id, name) VALUES (1, 'payment')`)
	run := func(name string, at time.Time) {
		exec(`INSERT INTO scenario_runs (scenario, params, started_at, ends_at) VALUES ($1, '{}', $2, $3)`, name, at, at.Add(time.Minute))
	}
	incident := func(id int64, at time.Time) {
		exec(`INSERT INTO incidents (incident_id, fingerprint, service_id, status, title, opened_at, updated_at, first_window, last_window)
			VALUES ($1, 'x:payment:health', 1, 'resolved', 'payment degraded', $2, $2, $2, $2)`, id, at)
	}
	// 1: during one outage. 2: during no run. 3: spanning two runs.
	run("payment_outage", t0)
	incident(1, t0)
	incident(2, t0.Add(time.Hour))
	run("payment_outage", t0.Add(2*time.Hour))
	run("payment_db_slowdown", t0.Add(2*time.Hour+10*time.Second))
	incident(3, t0.Add(2*time.Hour))
	for _, tr := range []string{"a", "b", "c"} {
		exec(`INSERT INTO spans (trace_id, span_id, service_id, operation, kind, start_time, end_time, status)
			VALUES ($1, 's', 1, 'POST /authorize', 'server', $2, $3, 'error')`, tr, t0.Add(time.Second), t0.Add(2*time.Second))
	}
	// An AI report that failed validation must not earn credit.
	exec(`INSERT INTO investigations (incident_id, state, model, error, finished_at) VALUES (1, 'failed', 'some-model', 'invalid', now())`)

	scores, err := Evaluate(ctx, pool, NewCollector(pool, incidents.DefaultRules()), NewJobs(pool))
	if err != nil {
		t.Fatal(err)
	}
	want := []struct {
		id              int64
		source, verdict string
	}{{1, "evidence-only", "correct"}, {1, "some-model", "failed"}, {2, "evidence-only", "ungraded"}, {3, "evidence-only", "ungraded"}}
	if len(scores) != len(want) {
		t.Fatalf("got %d scores: %+v", len(scores), scores)
	}
	for i, w := range want {
		if g := scores[i]; g.IncidentID != w.id || g.Source != w.source || g.Verdict != w.verdict {
			t.Errorf("score %d = %+v, want %+v", i, g, w)
		}
	}
}
