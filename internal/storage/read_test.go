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
