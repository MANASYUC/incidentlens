// Package queue is a durable job queue on a PostgreSQL table.
//
// Guarantees: a job is processed at least once. A worker claims a job by
// taking a lease (a random token plus an expiry). If the worker dies, the
// lease expires and another worker reclaims the job. Completing or failing a
// job checks the token, so a worker whose lease was taken over cannot
// overwrite the new owner's result. Exactly-once *effects* come from the
// writes themselves being idempotent (unique keys), not from the queue.
package queue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrLeaseLost means the job was reclaimed by another worker (or finished)
// before this worker could complete it. The caller must roll back.
var ErrLeaseLost = errors.New("queue: lease lost")

// ErrFull means too many jobs are pending; producers should retry later.
var ErrFull = errors.New("queue: too many pending jobs")

// Job is a claimed unit of work.
type Job struct {
	ID          int64
	BatchID     string
	Payload     json.RawMessage
	Attempts    int
	MaxAttempts int
	LeaseToken  uuid.UUID
}

// Queue wraps the telemetry_jobs table.
type Queue struct {
	pool *pgxpool.Pool
	// MaxPending bounds queue growth. Zero means unlimited.
	MaxPending int
	// Backoff returns the delay before retry number attempt (1-based).
	Backoff func(attempt int) time.Duration
}

// New returns a Queue with default limits.
func New(pool *pgxpool.Pool) *Queue {
	return &Queue{pool: pool, MaxPending: 10000, Backoff: DefaultBackoff}
}

// DefaultBackoff is exponential, 1s, 2s, 4s ... capped at 60s.
func DefaultBackoff(attempt int) time.Duration {
	d := time.Second << max(attempt-1, 0)
	return min(d, time.Minute)
}

// Enqueue stores a job durably. It returns inserted=false, with no error,
// when a job with the same batchID already exists: a retried batch is
// accepted again but not queued twice.
func (q *Queue) Enqueue(ctx context.Context, batchID string, payload []byte, items int) (inserted bool, err error) {
	if q.MaxPending > 0 {
		var pending int
		// Counting through the partial index is cheap at this scale.
		if err := q.pool.QueryRow(ctx,
			`SELECT count(*) FROM telemetry_jobs WHERE state = 'pending'`).Scan(&pending); err != nil {
			return false, err
		}
		if pending >= q.MaxPending {
			return false, ErrFull
		}
	}
	tag, err := q.pool.Exec(ctx,
		`INSERT INTO telemetry_jobs (batch_id, payload, item_count) VALUES ($1, $2, $3)
		 ON CONFLICT (batch_id) DO NOTHING`, batchID, payload, items)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// Claim takes the oldest available job and leases it for lease. It returns
// (nil, nil) when nothing is available. Available means pending and due, or
// running with an expired lease (its worker presumably died) and attempts
// left. FailExhausted handles expired jobs that have none left.
//
// FOR UPDATE SKIP LOCKED lets many workers claim concurrently: each one
// skips rows another transaction has locked instead of waiting on them, so
// no two workers can claim the same job.
func (q *Queue) Claim(ctx context.Context, lease time.Duration) (*Job, error) {
	token := uuid.New()
	var j Job
	err := q.pool.QueryRow(ctx, `
		UPDATE telemetry_jobs SET
		    state = 'running',
		    attempts = attempts + 1,
		    lease_token = $1,
		    lease_expires_at = now() + $2::float8 * interval '1 second'
		WHERE job_id = (
		    SELECT job_id FROM telemetry_jobs
		    WHERE (state = 'pending' AND available_at <= now())
		       OR (state = 'running' AND lease_expires_at < now() AND attempts < max_attempts)
		    ORDER BY available_at
		    LIMIT 1
		    FOR UPDATE SKIP LOCKED
		)
		RETURNING job_id, batch_id, payload, attempts, max_attempts, lease_token`,
		token, lease.Seconds(),
	).Scan(&j.ID, &j.BatchID, &j.Payload, &j.Attempts, &j.MaxAttempts, &j.LeaseToken)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("claim: %w", err)
	}
	return &j, nil
}

// Execer is satisfied by pgx.Tx and *pgxpool.Pool.
type Execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// Complete marks the job done inside tx, the same transaction that wrote the
// job's results. Either both commit or neither does. It returns ErrLeaseLost
// if this worker no longer owns the job; the caller must then roll back.
func (q *Queue) Complete(ctx context.Context, tx Execer, j *Job) error {
	tag, err := tx.Exec(ctx, `
		UPDATE telemetry_jobs SET state = 'done', completed_at = clock_timestamp(),
		    payload = NULL, lease_token = NULL, lease_expires_at = NULL, last_error = NULL
		WHERE job_id = $1 AND lease_token = $2 AND state = 'running'`, j.ID, j.LeaseToken)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrLeaseLost
	}
	return nil
}

// Fail records cause. The job is retried after a backoff, or moved to
// 'failed' once it has used all its attempts.
func (q *Queue) Fail(ctx context.Context, j *Job, cause error) error {
	msg := cause.Error()
	if len(msg) > 1000 {
		msg = msg[:1000]
	}
	if j.Attempts >= j.MaxAttempts {
		_, err := q.pool.Exec(ctx, `
			UPDATE telemetry_jobs SET state = 'failed', last_error = $3,
			    lease_token = NULL, lease_expires_at = NULL
			WHERE job_id = $1 AND lease_token = $2`, j.ID, j.LeaseToken, msg)
		return err
	}
	_, err := q.pool.Exec(ctx, `
		UPDATE telemetry_jobs SET state = 'pending', last_error = $3,
		    available_at = now() + $4::float8 * interval '1 second',
		    lease_token = NULL, lease_expires_at = NULL
		WHERE job_id = $1 AND lease_token = $2`, j.ID, j.LeaseToken, msg, q.Backoff(j.Attempts).Seconds())
	return err
}

// FailExhausted moves reclaimed jobs that have already used every attempt
// to 'failed'. A job whose worker keeps crashing would otherwise be
// reclaimed forever.
func (q *Queue) FailExhausted(ctx context.Context) (int64, error) {
	tag, err := q.pool.Exec(ctx, `
		UPDATE telemetry_jobs SET state = 'failed',
		    last_error = coalesce(last_error, 'lease expired after final attempt'),
		    lease_token = NULL, lease_expires_at = NULL
		WHERE state = 'running' AND lease_expires_at < now() AND attempts >= max_attempts`)
	return tag.RowsAffected(), err
}

// Stats describes queue health for dashboards and alerts.
type Stats struct {
	Pending          int      `json:"pending"`
	Running          int      `json:"running"`
	Failed           int      `json:"failed"`
	DoneLast5Min     int      `json:"done_last_5m"`
	ItemsLast5Min    int      `json:"items_last_5m"`
	OldestPendingAge *float64 `json:"oldest_pending_age_seconds"`
}

// Stats returns current counts and the age of the oldest pending job.
func (q *Queue) Stats(ctx context.Context) (Stats, error) {
	var s Stats
	err := q.pool.QueryRow(ctx, `
		SELECT
		  count(*) FILTER (WHERE state = 'pending'),
		  count(*) FILTER (WHERE state = 'running'),
		  count(*) FILTER (WHERE state = 'failed'),
		  count(*) FILTER (WHERE state = 'done' AND completed_at > now() - interval '5 minutes'),
		  coalesce(sum(item_count) FILTER (WHERE state = 'done' AND completed_at > now() - interval '5 minutes'), 0),
		  EXTRACT(EPOCH FROM now() - min(created_at) FILTER (WHERE state = 'pending'))::float8
		FROM telemetry_jobs
		WHERE state <> 'done' OR completed_at > now() - interval '5 minutes'`,
	).Scan(&s.Pending, &s.Running, &s.Failed, &s.DoneLast5Min, &s.ItemsLast5Min, &s.OldestPendingAge)
	return s, err
}

// PruneDone deletes completed jobs older than age. Their batch IDs stop
// being deduplicated after that, which is fine because producers only retry
// for seconds, not hours.
func (q *Queue) PruneDone(ctx context.Context, age time.Duration) (int64, error) {
	tag, err := q.pool.Exec(ctx,
		`DELETE FROM telemetry_jobs WHERE state = 'done' AND completed_at < now() - $1::float8 * interval '1 second'`, age.Seconds())
	return tag.RowsAffected(), err
}

// PruneFailed deletes failed jobs older than age. They are kept that long so
// their payload and last_error can be inspected.
func (q *Queue) PruneFailed(ctx context.Context, age time.Duration) (int64, error) {
	tag, err := q.pool.Exec(ctx,
		`DELETE FROM telemetry_jobs WHERE state = 'failed' AND created_at < now() - $1::float8 * interval '1 second'`, age.Seconds())
	return tag.RowsAffected(), err
}
