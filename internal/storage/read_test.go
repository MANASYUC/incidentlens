package storage

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/MANASYUC/incidentlens/internal/testdb"
)

func TestGraphSampleIsAFailingTraceWhenTheEdgeHasErrors(t *testing.T) {
	pool := testdb.New(t)
	ctx := context.Background()
	var svc int32
	if err := pool.QueryRow(ctx, `INSERT INTO services (name) VALUES ('checkout') RETURNING service_id`).Scan(&svc); err != nil {
		t.Fatal(err)
	}
	t0 := time.Now().UTC().Add(-5 * time.Minute)
	// 10 calls; odd ones fail. Trace IDs sort so that max(trace_id) is a success.
	for i := range 10 {
		status := "ok"
		if i%2 == 1 {
			status = "error"
		}
		start := t0.Add(time.Duration(i) * time.Second)
		_, err := pool.Exec(ctx, `
			INSERT INTO spans (trace_id, span_id, service_id, operation, kind, start_time, end_time, status, peer_service)
			VALUES ($1, 'a', $2, 'POST payment', 'client', $3, $4, $5, 'payment')`,
			fmt.Sprintf("t%02d-%s", 20-i, status), svc, start, start.Add(10*time.Millisecond), status)
		if err != nil {
			t.Fatal(err)
		}
	}
	edges, err := New(pool).Graph(ctx, t0.Add(-time.Minute), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(edges) != 1 || edges[0].Errors != 5 || edges[0].SampleTraceID != "t11-error" {
		t.Fatalf("edges = %+v, want sample t11-error (the latest failing call)", edges)
	}

	// With no errors, the sample is the latest call.
	if _, err := pool.Exec(ctx, `UPDATE spans SET status = 'ok'`); err != nil {
		t.Fatal(err)
	}
	edges, _ = New(pool).Graph(ctx, t0.Add(-time.Minute), time.Now())
	if edges[0].SampleTraceID != "t11-error" {
		t.Fatalf("sample = %s, want t11-error (latest call)", edges[0].SampleTraceID)
	}
}

func TestGraphNamesCalleeFromItsServerSpan(t *testing.T) {
	pool := testdb.New(t)
	ctx := context.Background()
	ids := map[string]int32{}
	for _, n := range []string{"web", "payment", "10.0.3.17", "postgres"} {
		var id int32
		if err := pool.QueryRow(ctx, `INSERT INTO services (name) VALUES ($1) RETURNING service_id`, n).Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids[n] = id
	}
	t0 := time.Now().UTC().Add(-time.Minute)
	span := func(trace, id, parent, svc, kind, peer string) {
		var p, pe *string
		if parent != "" {
			p = &parent
		}
		if peer != "" {
			pe = &peer
		}
		_, err := pool.Exec(ctx, `
			INSERT INTO spans (trace_id, span_id, parent_span_id, service_id, operation, kind, start_time, end_time, status, peer_service)
			VALUES ($1, $2, $3, $4, 'op', $5, $6, $7, 'ok', $8)`,
			trace, id, p, ids[svc], kind, t0, t0.Add(5*time.Millisecond), pe)
		if err != nil {
			t.Fatal(err)
		}
	}
	// web only knew payment's IP; payment's own server span names it.
	span("t1", "a", "", "web", "client", "10.0.3.17")
	span("t1", "b", "a", "payment", "server", "")
	// payment calls an uninstrumented database: only the peer name exists.
	span("t1", "c", "b", "payment", "client", "postgres")
	// A client span with neither a child nor a peer draws no edge.
	span("t2", "a", "", "web", "client", "")

	edges, err := New(pool).Graph(ctx, t0.Add(-time.Minute), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	got := []string{}
	for _, e := range edges {
		got = append(got, e.From+"->"+e.To)
	}
	if fmt.Sprint(got) != "[payment->postgres web->payment]" {
		t.Fatalf("edges = %v, want [payment->postgres web->payment]", got)
	}
}
