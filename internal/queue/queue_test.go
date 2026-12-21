package queue

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/MANASYUC/incidentlens/internal/testdb"
)

func TestLeaseExpiryAndStaleCompletion(t *testing.T) {
	pool := testdb.New(t)
	q := New(pool)
	ctx := context.Background()
	if _, err := q.Enqueue(ctx, "b1", []byte(`{}`), 1); err != nil {
		t.Fatal(err)
	}

	first, err := q.Claim(ctx, 200*time.Millisecond)
	if err != nil || first == nil {
		t.Fatalf("claim: %v %v", first, err)
	}
	if j, _ := q.Claim(ctx, time.Second); j != nil {
		t.Fatal("job claimed twice while the lease was valid")
	}

	time.Sleep(300 * time.Millisecond) // first worker "hangs" past its lease
	second, err := q.Claim(ctx, time.Minute)
	if err != nil || second == nil {
		t.Fatalf("reclaim: %v %v", second, err)
	}
	if second.Attempts != 2 {
		t.Errorf("attempts = %d, want 2", second.Attempts)
	}

	// The first worker wakes up and tries to complete: rejected.
	if err := q.Complete(ctx, pool, first); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("stale complete err = %v, want ErrLeaseLost", err)
	}
	if err := q.Complete(ctx, pool, second); err != nil {
		t.Fatalf("complete: %v", err)
	}
}

func TestFailRetriesThenGivesUp(t *testing.T) {
	pool := testdb.New(t)
	q := New(pool)
	q.Backoff = func(int) time.Duration { return 0 }
	ctx := context.Background()
	_, _ = q.Enqueue(ctx, "b1", []byte(`{}`), 1)
	_, _ = pool.Exec(ctx, `UPDATE telemetry_jobs SET max_attempts = 2`)

	for attempt := 1; attempt <= 2; attempt++ {
		j, err := q.Claim(ctx, time.Minute)
		if err != nil || j == nil {
			t.Fatalf("attempt %d: claim %v %v", attempt, j, err)
		}
		if err := q.Fail(ctx, j, errors.New("boom")); err != nil {
			t.Fatal(err)
		}
	}
	var state, lastErr string
	_ = pool.QueryRow(ctx, `SELECT state, last_error FROM telemetry_jobs`).Scan(&state, &lastErr)
	if state != "failed" || lastErr != "boom" {
		t.Errorf("state=%q last_error=%q, want failed/boom", state, lastErr)
	}
	if j, _ := q.Claim(ctx, time.Minute); j != nil {
		t.Error("failed job was claimed again")
	}
}

func TestEnqueueBackpressure(t *testing.T) {
	pool := testdb.New(t)
	q := New(pool)
	q.MaxPending = 1
	ctx := context.Background()
	if _, err := q.Enqueue(ctx, "a", []byte(`{}`), 1); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Enqueue(ctx, "b", []byte(`{}`), 1); !errors.Is(err, ErrFull) {
		t.Fatalf("err = %v, want ErrFull", err)
	}
}

// A job whose worker dies every time never reaches Fail, so the attempt
// limit must also hold when expired leases are reclaimed.
func TestCrashingJobStopsAtMaxAttempts(t *testing.T) {
	pool := testdb.New(t)
	q := New(pool)
	ctx := context.Background()
	if _, err := q.Enqueue(ctx, "poison", []byte(`{}`), 1); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE telemetry_jobs SET max_attempts = 2`); err != nil {
		t.Fatal(err)
	}

	for attempt := 1; attempt <= 2; attempt++ {
		if j, err := q.Claim(ctx, 10*time.Millisecond); err != nil || j == nil {
			t.Fatalf("attempt %d: claim %v %v", attempt, j, err)
		}
		time.Sleep(30 * time.Millisecond) // the worker is gone; the lease runs out
	}
	if j, err := q.Claim(ctx, time.Minute); err != nil || j != nil {
		t.Fatalf("third claim = %+v, %v; want none after 2 of 2 attempts", j, err)
	}
	if n, err := q.FailExhausted(ctx); err != nil || n != 1 {
		t.Fatalf("FailExhausted = %d, %v; want 1", n, err)
	}
	st, err := q.Stats(ctx)
	if err != nil || st.Failed != 1 {
		t.Errorf("stats = %+v, %v; want the job visible as failed", st, err)
	}
}
