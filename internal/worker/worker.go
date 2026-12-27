// Package worker processes queued telemetry jobs with a bounded pool.
package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/MANASYUC/incidentlens/internal/queue"
	"github.com/MANASYUC/incidentlens/internal/storage"
	"github.com/MANASYUC/incidentlens/internal/telemetry"
)

// Config tunes the worker pool.
type Config struct {
	Concurrency  int           // goroutines claiming jobs
	Lease        time.Duration // how long a claim is valid
	PollInterval time.Duration // sleep when the queue is empty
	// BeforeComplete, if set, runs after the writes and before the job is
	// marked done. Tests use it to simulate a crash at the worst moment.
	BeforeComplete func(ctx context.Context, j *queue.Job) error
}

// Worker owns the processing loop.
type Worker struct {
	cfg    Config
	q      *queue.Queue
	store  *storage.Store
	logger *slog.Logger
}

// New returns a Worker with defaults filled in.
func New(cfg Config, q *queue.Queue, store *storage.Store, logger *slog.Logger) *Worker {
	if cfg.Concurrency <= 0 {
		cfg.Concurrency = 4
	}
	if cfg.Lease <= 0 {
		cfg.Lease = 30 * time.Second
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = 500 * time.Millisecond
	}
	return &Worker{cfg: cfg, q: q, store: store, logger: logger}
}

// Run processes jobs until ctx is cancelled. A job in flight when ctx ends
// is abandoned; its lease expires and another worker picks it up.
func (w *Worker) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for i := range w.cfg.Concurrency {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w.loop(ctx, i)
		}()
	}
	wg.Wait()
}

func (w *Worker) loop(ctx context.Context, id int) {
	for ctx.Err() == nil {
		processed, err := w.ProcessOne(ctx)
		if err != nil && ctx.Err() == nil {
			w.logger.Warn("job failed", "worker", id, "err", err)
		}
		if !processed {
			select {
			case <-ctx.Done():
			case <-time.After(w.cfg.PollInterval):
			}
		}
	}
}

// ProcessOne claims and processes a single job. processed is false when the
// queue had nothing available.
func (w *Worker) ProcessOne(ctx context.Context) (processed bool, err error) {
	j, err := w.q.Claim(ctx, w.cfg.Lease)
	if err != nil || j == nil {
		return false, err
	}
	if err := w.process(ctx, j); err != nil {
		if errors.Is(err, queue.ErrLeaseLost) {
			// Someone else owns it now; their result wins. Nothing to record.
			return true, err
		}
		if ferr := w.q.Fail(context.WithoutCancel(ctx), j, err); ferr != nil {
			return true, fmt.Errorf("%w (and recording failure: %v)", err, ferr)
		}
		return true, err
	}
	return true, nil
}

func (w *Worker) process(ctx context.Context, j *queue.Job) error {
	var b telemetry.Batch
	if err := json.Unmarshal(j.Payload, &b); err != nil {
		return fmt.Errorf("decode payload: %w", err)
	}
	// One transaction: the writes and the "done" mark commit together.
	return pgx.BeginFunc(ctx, w.store.Pool(), func(tx pgx.Tx) error {
		res, err := storage.WriteBatch(ctx, tx, &b)
		if err != nil {
			return err
		}
		if w.cfg.BeforeComplete != nil {
			if err := w.cfg.BeforeComplete(ctx, j); err != nil {
				return err
			}
		}
		if err := w.q.Complete(ctx, tx, j); err != nil {
			return err
		}
		w.logger.Debug("job done", "job_id", j.ID, "spans", res.SpansInserted, "logs", res.LogsInserted)
		return nil
	})
}

// doneJobAge is how long finished jobs are kept, which is also how long a
// repeated batch ID is recognised.
const doneJobAge = time.Hour

// Maintain runs housekeeping every 30 seconds until ctx ends.
func (w *Worker) Maintain(ctx context.Context, retention time.Duration) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		if err := w.MaintainOnce(ctx, retention); err != nil && ctx.Err() == nil {
			w.logger.Warn("housekeeping failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// MaintainOnce fails jobs that used up their attempts, deletes old jobs, and
// deletes telemetry older than retention. Incidents and investigations are
// kept: they are small, and they are the history people look back at. Every
// step runs even when an earlier one fails.
func (w *Worker) MaintainOnce(ctx context.Context, retention time.Duration) error {
	n, exhausted := w.q.FailExhausted(ctx)
	if n > 0 {
		w.logger.Warn("jobs moved to failed after final lease expired", "count", n)
	}
	_, done := w.q.PruneDone(ctx, doneJobAge)
	_, failed := w.q.PruneFailed(ctx, retention)
	return errors.Join(exhausted, done, failed, w.store.Prune(ctx, retention))
}
