package investigate

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/MANASYUC/incidentlens/internal/incidents"
	"github.com/MANASYUC/incidentlens/internal/testdb"
)

// TestCollectPaymentDBSlowdown builds a small payment database slowdown:
// checkout calls payment, payment's INSERT into the uninstrumented demo-db
// takes 1.5 s. Both services hold incidents. The evidence must blame the
// database for payment and payment for checkout, with citable IDs.
func TestCollectPaymentDBSlowdown(t *testing.T) {
	pool := testdb.New(t)
	ctx := context.Background()
	ids := map[string]int32{}
	for _, n := range []string{"checkout", "payment"} {
		var id int32
		if err := pool.QueryRow(ctx, `INSERT INTO services (name) VALUES ($1) RETURNING service_id`, n).Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids[n] = id
	}
	t0 := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	incident := func(svc string) int64 {
		var id int64
		err := pool.QueryRow(ctx, `
			INSERT INTO incidents (fingerprint, service_id, status, title, opened_at, updated_at, first_window, last_window, peak_p95_ms)
			VALUES ($1, $2, 'resolved', $3, $4, $4, $4, $5, 1500) RETURNING incident_id`,
			"test:"+svc+":health", ids[svc], svc+" degraded", t0, t0.Add(30*time.Second)).Scan(&id)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	pay, chk := incident("payment"), incident("checkout")

	// Five healthy baseline windows, then two slow ones.
	for i := -5; i < 2; i++ {
		p95 := 2.0
		if i >= 0 {
			p95 = 1500
		}
		for _, svc := range []string{"checkout", "payment"} {
			exec(`INSERT INTO metric_windows (service_id, window_start, request_count, error_count, p50_ms, p95_ms)
				VALUES ($1, $2, 100, 0, 1, $3)`, ids[svc], t0.Add(time.Duration(i)*30*time.Second), p95)
		}
	}
	span := func(trace, id, parent, svc, op, kind string, at time.Time, ms float64, status, peer string) {
		var p, ps *string
		if parent != "" {
			p = &parent
		}
		if peer != "" {
			ps = &peer
		}
		exec(`INSERT INTO spans (trace_id, span_id, parent_span_id, service_id, operation, kind, start_time, end_time, status, peer_service)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
			trace, id, p, ids[svc], op, kind, at, at.Add(time.Duration(ms*float64(time.Millisecond))), status, ps)
	}
	for i := 0; i < 25; i++ {
		tr := fmt.Sprintf("trace%02d", i)
		at := t0.Add(time.Duration(i) * time.Second)
		span(tr, "c1", "", "checkout", "POST /checkout", "server", at, 1510, "error", "")
		span(tr, "c2", "c1", "checkout", "POST payment", "client", at, 1505, "error", "payment")
		span(tr, "p1", "c2", "payment", "POST /authorize", "server", at, 1502, "ok", "")
		span(tr, "p2", "p1", "payment", "INSERT payments", "client", at, 1500, "ok", "demo-db")
		exec(`INSERT INTO logs (event_id, recorded_at, service_id, level, message, trace_id) VALUES ($1, $2, $3, 'ERROR', 'payment call timed out', $4)`,
			"ev"+tr, at, ids["checkout"], tr)
	}
	// A request well outside the incident window must be ignored.
	span("old", "c1", "", "checkout", "POST /checkout", "server", t0.Add(-10*time.Minute), 3000, "error", "")

	c := NewCollector(pool, incidents.DefaultRules())

	e, err := c.Collect(ctx, pay)
	if err != nil {
		t.Fatal(err)
	}
	if e.Baseline.Windows != 5 || e.Baseline.P95Ms == nil || *e.Baseline.P95Ms != 2 {
		t.Errorf("baseline = %+v, want 5 windows at 2 ms", e.Baseline)
	}
	if len(e.Windows) != 2 || !e.Windows[0].Unhealthy || len(e.Problem) != 1 || e.Problem[0] != "latency" {
		t.Errorf("windows = %+v problem = %v", e.Windows, e.Problem)
	}
	if len(e.Causes) != 1 || e.Causes[0].Dependency != "demo-db" || e.Causes[0].Instrumented || e.Causes[0].Count != 25 {
		t.Fatalf("payment causes = %+v, want 25 slow calls to uninstrumented demo-db", e.Causes)
	}
	if got := e.Causes[0].Examples[0].CallID; got != "span:trace00:p2" {
		t.Errorf("example call = %q, want the INSERT span", got)
	}
	if len(e.Callers) != 1 || e.Callers[0].Service != "checkout" || e.Callers[0].Calls != 25 {
		t.Errorf("callers = %+v", e.Callers)
	}
	if len(e.Related) != 1 || e.Related[0].IncidentID != chk || e.Related[0].Relation != "caller" {
		t.Errorf("related = %+v, want checkout as a caller", e.Related)
	}

	e, err = c.Collect(ctx, chk)
	if err != nil {
		t.Fatal(err)
	}
	var errCause *Cause
	for i := range e.Causes {
		if e.Causes[i].Kind == "errors" {
			errCause = &e.Causes[i]
		}
	}
	if errCause == nil || errCause.Dependency != "payment" || !errCause.Instrumented || errCause.Count != 25 {
		t.Fatalf("checkout causes = %+v, want 25 errors in calls to payment", e.Causes)
	}
	if len(e.Logs) != 1 || e.Logs[0].Count != 25 || e.Logs[0].ExampleID != "log:evtrace00" {
		t.Errorf("logs = %+v", e.Logs)
	}
	if len(e.Related) != 1 || e.Related[0].IncidentID != pay || e.Related[0].Relation != "dependency" {
		t.Errorf("related = %+v, want payment as a dependency", e.Related)
	}
	r := Deterministic(e)
	if ps := Validate(r, e); len(ps) != 0 {
		t.Errorf("report on real rows fails validation: %v", ps)
	}

	if _, err := c.Collect(ctx, 9999); !errors.Is(err, incidents.ErrNotFound) {
		t.Errorf("unknown incident err = %v", err)
	}
}
