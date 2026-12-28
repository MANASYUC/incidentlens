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
			recompute(t, w.store)
			return
		}
	}
}

func recompute(t *testing.T, s *storage.Store) {
	t.Helper()
	if _, err := s.RecomputeMetrics(context.Background()); err != nil {
		t.Fatalf("RecomputeMetrics: %v", err)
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
	recompute(t, store) // one of the two may have skipped its turn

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

// Metrics are recomputed while another worker's batch for the same window is
// written but not committed. The recompute cannot see it, so the batch's own
// mark must bring the window up to date afterwards.
func TestRecomputeDuringAnOpenWriteDoesNotLoseCounts(t *testing.T) {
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

	written, commit := make(chan struct{}), make(chan struct{})
	slow := New(Config{BeforeComplete: func(context.Context, *queue.Job) error {
		close(written)
		<-commit
		return nil
	}}, q, store, quiet)
	var wg sync.WaitGroup
	wg.Go(func() {
		if _, err := slow.ProcessOne(context.Background()); err != nil {
			t.Error(err)
		}
	})
	<-written
	if _, err := New(Config{}, q, store, quiet).ProcessOne(context.Background()); err != nil {
		t.Fatal(err)
	}
	recompute(t, store)
	if n := count(t, pool, `SELECT request_count FROM metric_windows`); n != 10 {
		t.Errorf("before the slow commit: request_count = %d, want 10", n)
	}
	close(commit)
	wg.Wait()
	recompute(t, store)
	if n := count(t, pool, `SELECT request_count FROM metric_windows`); n != 20 {
		t.Errorf("request_count = %d, want 20", n)
	}
	if n, err := store.RecomputeMetrics(t.Context()); n != 0 || err != nil {
		t.Errorf("nothing changed, yet %d windows were recomputed (err %v)", n, err)
	}
}

// Housekeeping deletes exactly what is past its age, and never an incident.
func TestMaintainOnceKeepsOnlyWhatIsInRetention(t *testing.T) {
	pool := testdb.New(t)
	q, store := queue.New(pool), storage.New(pool)
	w := New(Config{}, q, store, quiet)
	now := time.Now().UTC()
	// Metric windows outlive raw telemetry, but not for ever.
	for name, age := range map[string]time.Duration{"ancient": 15 * 24 * time.Hour, "old": 25 * time.Hour, "fresh": 23 * time.Hour} {
		b := fixture(name, 10, now.Add(-age))
		for i := range b.Spans {
			b.Spans[i].TraceID = fmt.Sprintf("%032x", int(age.Hours())*1000+i)
		}
		b.Logs = []telemetry.Log{{EventID: name, Timestamp: now.Add(-age), Service: "checkout", Level: "info", Message: name}}
		enqueue(t, q, b)
	}
	drain(t, w)
	if _, err := pool.Exec(t.Context(), `
		INSERT INTO incidents (fingerprint, service_id, status, title, opened_at, updated_at, resolved_at, first_window, last_window)
		SELECT 'x', service_id, 'resolved', 'old incident', now() - interval '30 days', now() - interval '30 days',
		       now() - interval '30 days', now() - interval '30 days', now() - interval '30 days' FROM services;
		-- One finished job is past an hour old, the other is not.
		UPDATE telemetry_jobs SET completed_at = now() - interval '2 hours' WHERE batch_id IN ('ancient', 'old');
		INSERT INTO telemetry_jobs (batch_id, item_count, state, created_at) VALUES
		    ('failed-old', 1, 'failed', now() - interval '25 hours'),
		    ('failed-fresh', 1, 'failed', now() - interval '1 hour');
		-- Its worker died on the last attempt: fail it rather than retry for ever.
		INSERT INTO telemetry_jobs (batch_id, item_count, state, attempts, lease_expires_at) VALUES
		    ('exhausted', 1, 'running', 5, now() - interval '1 second'),
		    ('still-leased', 1, 'running', 5, now() + interval '1 minute')`); err != nil {
		t.Fatal(err)
	}

	for range 2 { // running it again changes nothing
		if err := w.MaintainOnce(t.Context(), 24*time.Hour); err != nil {
			t.Fatal(err)
		}
		for sql, want := range map[string]int{
			`SELECT count(*) FROM spans`: 10,
			`SELECT count(*) FROM spans WHERE start_time < now() - interval '24 hours'`: 0,
			`SELECT count(*) FROM logs`: 1,
			`SELECT count(*) FROM metric_windows WHERE window_start < now() - interval '14 days'`:       0,
			`SELECT sum(request_count) FROM metric_windows`:                                             20,
			`SELECT count(*) FROM incidents`:                                                            1,
			`SELECT count(*) FROM telemetry_jobs WHERE batch_id IN ('old', 'failed-old')`:               0,
			`SELECT count(*) FROM telemetry_jobs WHERE batch_id IN ('fresh', 'failed-fresh')`:           2,
			`SELECT count(*) FROM telemetry_jobs WHERE batch_id = 'exhausted' AND state = 'failed'`:     1,
			`SELECT count(*) FROM telemetry_jobs WHERE batch_id = 'still-leased' AND state = 'running'`: 1,
		} {
			if n := count(t, pool, sql); n != want {
				t.Errorf("%s = %d, want %d", sql, n, want)
			}
		}
	}
}

// Workers are stopped mid-job over and over, as in a rolling restart. Every
// accepted batch must still end up stored exactly once.
func TestRepeatedRestartsLoseNothing(t *testing.T) {
	pool := testdb.New(t)
	q, store := queue.New(pool), storage.New(pool)
	q.Backoff = func(int) time.Duration { return 0 }
	base := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	const batches, perBatch = 30, 10
	for i := range batches {
		b := fixture(fmt.Sprintf("b%d", i), perBatch, base)
		for j := range b.Spans {
			b.Spans[j].TraceID = fmt.Sprintf("%016x%016x", i+1, j+1)
		}
		enqueue(t, q, b)
	}
	// Interruptions are not the job's fault, but each uses an attempt.
	if _, err := pool.Exec(t.Context(), `UPDATE telemetry_jobs SET max_attempts = 1000`); err != nil {
		t.Fatal(err)
	}
	cfg := Config{Concurrency: 4, Lease: 200 * time.Millisecond, PollInterval: 5 * time.Millisecond,
		BeforeComplete: func(ctx context.Context, _ *queue.Job) error {
			select { // hold each job open long enough to be interrupted
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(15 * time.Millisecond):
				return nil
			}
		}}
	restarts := 0
	for ; count(t, pool, `SELECT count(*) FROM telemetry_jobs WHERE state = 'done'`) < batches; restarts++ {
		if restarts > 200 {
			t.Fatal("the queue did not drain across restarts")
		}
		ctx, stop := context.WithTimeout(t.Context(), 40*time.Millisecond)
		New(cfg, q, store, quiet).Run(ctx)
		stop()
	}
	recompute(t, store)
	if n := count(t, pool, `SELECT count(*) FROM spans`); n != batches*perBatch {
		t.Errorf("spans = %d, want %d", n, batches*perBatch)
	}
	if n := count(t, pool, `SELECT request_count FROM metric_windows`); n != batches*perBatch {
		t.Errorf("request_count = %d, want %d", n, batches*perBatch)
	}
	if n := count(t, pool, `SELECT sum(attempts)::int FROM telemetry_jobs`); n <= batches {
		t.Errorf("attempts = %d: nothing was interrupted, so this proved nothing", n)
	}
	t.Logf("drained across %d restarts", restarts)
}
