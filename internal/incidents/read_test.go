package incidents

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/MANASYUC/incidentlens/internal/testdb"
)

func TestStoreGetLinksRelatedIncidentsBySharedTraces(t *testing.T) {
	pool := testdb.New(t)
	ctx := context.Background()
	ids := map[string]int32{}
	for _, n := range []string{"checkout", "payment", "inventory"} {
		var id int32
		if err := pool.QueryRow(ctx, `INSERT INTO services (name) VALUES ($1) RETURNING service_id`, n).Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids[n] = id
	}
	t0 := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	incident := func(svc string) int64 {
		var id int64
		err := pool.QueryRow(ctx, `
			INSERT INTO incidents (fingerprint, service_id, status, title, opened_at, updated_at, first_window, last_window)
			VALUES ($1, $2, 'open', $3, $4, $4, $4, $4) RETURNING incident_id`,
			"test:"+svc+":health", ids[svc], svc+" degraded", t0).Scan(&id)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	span := func(trace, span, svc string, ms int, status string) {
		_, err := pool.Exec(ctx, `
			INSERT INTO spans (trace_id, span_id, service_id, operation, kind, start_time, end_time, status)
			VALUES ($1, $2, $3, 'op', 'server', $4, $5, $6)`,
			trace, span, ids[svc], t0.Add(time.Second), t0.Add(time.Second+time.Duration(ms)*time.Millisecond), status)
		if err != nil {
			t.Fatal(err)
		}
	}
	checkout, payment, inventory := incident("checkout"), incident("payment"), incident("inventory")
	// Two traces pass through checkout and payment; inventory is only in its own.
	span("t1", "a", "checkout", 900, "error")
	span("t1", "b", "payment", 800, "error")
	span("t2", "a", "checkout", 700, "ok")
	span("t2", "b", "payment", 650, "ok")
	span("t3", "a", "inventory", 20, "ok")
	if _, err := pool.Exec(ctx, `INSERT INTO incident_events (incident_id, recorded_at, kind, message, window_start) VALUES ($1, $2, 'opened', 'x', $2)`, checkout, t0); err != nil {
		t.Fatal(err)
	}

	s := NewStore(pool)
	d, err := s.Get(ctx, checkout)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Related) != 1 || d.Related[0].IncidentID != payment || d.Related[0].SharedTraces != 2 {
		t.Fatalf("related = %+v, want only payment with 2 shared traces (not inventory %d)", d.Related, inventory)
	}
	if len(d.SampleTraces) != 2 || d.SampleTraces[0].TraceID != "t1" {
		t.Errorf("sample traces = %+v, want t1 (the error) first", d.SampleTraces)
	}
	if len(d.Events) != 1 || d.Events[0].EvidenceID != "metric:checkout@2026-12-22T12:00:00Z" {
		t.Errorf("events = %+v", d.Events)
	}
	if _, err := s.Get(ctx, 9999); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing incident err = %v, want ErrNotFound", err)
	}
	active, err := s.List(ctx, "active", 50)
	if err != nil || len(active) != 3 {
		t.Errorf("active = %d (%v), want 3", len(active), err)
	}
	resolved, _ := s.List(ctx, "resolved", 50)
	if len(resolved) != 0 {
		t.Errorf("resolved = %d, want 0", len(resolved))
	}
}
