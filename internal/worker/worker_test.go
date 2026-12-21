package worker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"encoding/json"

	"github.com/MANASYUC/incidentlens/internal/queue"
	"github.com/MANASYUC/incidentlens/internal/storage"
	"github.com/MANASYUC/incidentlens/internal/telemetry"
	"github.com/MANASYUC/incidentlens/internal/testdb"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

// fixture builds a batch of n checkout server spans in one 30s window.
// Every 5th span is an error; span i lasts (i+1) ms.
func fixture(batchID string, n int, base time.Time) telemetry.Batch {
	b := telemetry.Batch{SchemaVersion: 1, BatchID: batchID}
	for i := range n {
		st := base.Add(time.Duration(i) * 100 * time.Millisecond)
		status := telemetry.StatusOK
		if i%5 == 0 {
			status = telemetry.StatusError
		}
		b.Spans = append(b.Spans, telemetry.Span{
			TraceID: fmt.Sprintf("%032x", i+1), SpanID: fmt.Sprintf("%016x", i+1),
			Service: "checkout", Operation: "POST /checkout", Kind: telemetry.KindServer,
			StartTime: st, EndTime: st.Add(time.Duration(i+1) * time.Millisecond), Status: status,
		})
	}
	return b
}

func enqueue(t *testing.T, q *queue.Queue, b telemetry.Batch) {
	t.Helper()
	payload, _ := json.Marshal(b)
	if _, err := q.Enqueue(context.Background(), b.BatchID, payload, len(b.Spans)+len(b.Logs)); err != nil {
		t.Fatal(err)
	}
}

func count(t *testing.T, pool *pgxpool.Pool, sql string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), sql).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func drain(t *testing.T, w *Worker) {
	t.Helper()
	for {
		ok, err := w.ProcessOne(context.Background())
		if err != nil {
			t.Fatalf("ProcessOne: %v", err)
		}
		if !ok {
			return
		}
	}
}

func TestMetricWindowMatchesFixture(t *testing.T) {
	pool := testdb.New(t)
	q, store := queue.New(pool), storage.New(pool)
	base := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	enqueue(t, q, fixture("b1", 100, base)) // 100 spans over 10s, all in one window
	drain(t, New(Config{}, q, store, quiet))

	ws, err := store.Metrics(context.Background(), "checkout", base.Add(-time.Minute), base.Add(time.Minute))
	if err != nil || len(ws) != 1 {
		t.Fatalf("windows = %v, err = %v", ws, err)
	}
	w := ws[0]
	if w.RequestCount != 100 || w.ErrorCount != 20 {
		t.Errorf("counts = %d/%d, want 100/20", w.RequestCount, w.ErrorCount)
	}
	// Durations are 1..100ms, so p95 by linear interpolation is 95.05ms.
	if w.P95Ms == nil || *w.P95Ms < 95.04 || *w.P95Ms > 95.06 {
		t.Errorf("p95 = %v, want 95.05", w.P95Ms)
	}
}

// Same spans in two different batches (a producer retry with a new ID, or a
// replay): raw rows and metrics must not double.
func TestDuplicateTelemetryIsStoredOnce(t *testing.T) {
	pool := testdb.New(t)
	q, store := queue.New(pool), storage.New(pool)
	base := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	enqueue(t, q, fixture("first", 50, base))
	enqueue(t, q, fixture("replay", 50, base))
	enqueue(t, q, fixture("first", 50, base)) // same batch ID: not even queued
	drain(t, New(Config{}, q, store, quiet))

	if n := count(t, pool, `SELECT count(*) FROM telemetry_jobs`); n != 2 {
		t.Errorf("jobs = %d, want 2", n)
	}
	if n := count(t, pool, `SELECT count(*) FROM spans`); n != 50 {
		t.Errorf("spans = %d, want 50", n)
	}
	if n := count(t, pool, `SELECT request_count FROM metric_windows`); n != 50 {
		t.Errorf("request_count = %d, want 50", n)
	}
}

// Two workers race over many jobs: every job is processed exactly once in
// effect, and each window's count equals the number of unique spans.
func TestConcurrentWorkersNoDuplicates(t *testing.T) {
	pool := testdb.New(t)
	q, store := queue.New(pool), storage.New(pool)
	base := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	for i := range 40 {
		b := fixture(fmt.Sprintf("b%d", i), 10, base)
		for j := range b.Spans { // unique IDs per batch, same window
			b.Spans[j].TraceID = fmt.Sprintf("%016x%016x", i+1, j+1)
		}
		enqueue(t, q, b)
	}
	var wg sync.WaitGroup
	for range 2 {
		w := New(Config{}, q, store, quiet)
		wg.Go(func() { drain(t, w) })
	}
	wg.Wait()

	if n := count(t, pool, `SELECT count(*) FROM telemetry_jobs WHERE state = 'done'`); n != 40 {
		t.Errorf("done jobs = %d, want 40", n)
	}
	if n := count(t, pool, `SELECT count(*) FROM spans`); n != 400 {
		t.Errorf("spans = %d, want 400", n)
	}
	if n := count(t, pool, `SELECT request_count FROM metric_windows`); n != 400 {
		t.Errorf("request_count = %d, want 400 (lost update between workers?)", n)
	}
}

// A worker "crashes" after writing but before completing. Its transaction
// rolls back, the lease expires, and a second worker finishes the job.
func TestCrashBeforeCompleteIsRecovered(t *testing.T) {
	pool := testdb.New(t)
	q, store := queue.New(pool), storage.New(pool)
	enqueue(t, q, fixture("b1", 20, time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)))

	crashing := New(Config{Lease: time.Second, BeforeComplete: func(context.Context, *queue.Job) error {
		return errors.New("simulated crash")
	}}, q, store, quiet)
	q.Backoff = func(int) time.Duration { return 0 }
	if _, err := crashing.ProcessOne(context.Background()); err == nil {
		t.Fatal("expected simulated crash")
	}
	if n := count(t, pool, `SELECT count(*) FROM spans`); n != 0 {
		t.Fatalf("spans = %d after rollback, want 0", n)
	}

	drain(t, New(Config{}, q, store, quiet))
	if n := count(t, pool, `SELECT count(*) FROM spans`); n != 20 {
		t.Errorf("spans = %d, want 20", n)
	}
	if n := count(t, pool, `SELECT attempts FROM telemetry_jobs`); n != 2 {
		t.Errorf("attempts = %d, want 2", n)
	}
}

// Worker A holds its transaction open after writing; worker B writes spans
// for the same window meanwhile. Without the per-window advisory lock, B
// computes the window without A's spans and overwrites A's numbers.
func TestOverlappingWindowWritesDoNotLoseCounts(t *testing.T) {
	pool := testdb.New(t)
	q, store := queue.New(pool), storage.New(pool)
	base := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	a := fixture("a", 10, base)
	b := fixture("b", 10, base)
	for j := range b.Spans {
		b.Spans[j].TraceID = fmt.Sprintf("%032x", 1000+j)
	}
	enqueue(t, q, a)
	enqueue(t, q, b)
	// The service already exists, as it would in steady state.
	if _, err := pool.Exec(context.Background(), `INSERT INTO services (name) VALUES ('checkout')`); err != nil {
		t.Fatal(err)
	}

	slow := New(Config{BeforeComplete: func(context.Context, *queue.Job) error {
		time.Sleep(300 * time.Millisecond)
		return nil
	}}, q, store, quiet)
	fast := New(Config{}, q, store, quiet)

	var wg sync.WaitGroup
	wg.Go(func() {
		if _, err := slow.ProcessOne(context.Background()); err != nil {
			t.Error(err)
		}
	})
	time.Sleep(100 * time.Millisecond)
	if _, err := fast.ProcessOne(context.Background()); err != nil {
		t.Fatal(err)
	}
	wg.Wait()

	if n := count(t, pool, `SELECT request_count FROM metric_windows`); n != 20 {
		t.Errorf("request_count = %d, want 20", n)
	}
}
