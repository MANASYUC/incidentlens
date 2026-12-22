package investigate

import (
	"context"
	"errors"
	"log/slog"
	"time"
)

// Investigator writes a report from an evidence bundle. The Claude
// implementation is in claude.go; tests use a fake.
type Investigator interface {
	Model() string
	Investigate(ctx context.Context, e *Evidence) (Result, error)
}

// Result is one model answer with its token usage.
type Result struct {
	Report Report
	// Model is the model that answered, which differs from the requested
	// one when a fallback served the request.
	Model        string
	InputTokens  int
	OutputTokens int
}

// TemporaryError marks a failure worth retrying: a timeout, rate limit or
// server error. Everything else (a refusal, malformed output, a bad
// request) fails the investigation at once instead of paying again.
type TemporaryError struct{ Err error }

func (e TemporaryError) Error() string { return e.Err.Error() }
func (e TemporaryError) Unwrap() error { return e.Err }

// Retryable reports whether err is worth another attempt.
func Retryable(err error) bool {
	var t TemporaryError
	return errors.As(err, &t) || errors.Is(err, context.DeadlineExceeded)
}

// Runner claims investigations and runs them one at a time.
type Runner struct {
	Jobs         *Jobs
	Collector    *Collector
	Investigator Investigator
	Logger       *slog.Logger
	// CallTimeout bounds one model call; the lease is a little longer.
	CallTimeout time.Duration
	Poll        time.Duration
}

// Run processes investigations until ctx ends.
func (r *Runner) Run(ctx context.Context) {
	poll := r.Poll
	if poll == 0 {
		poll = 2 * time.Second
	}
	t := time.NewTicker(poll)
	defer t.Stop()
	for {
		for {
			worked, err := r.RunOnce(ctx)
			if err != nil {
				r.Logger.Error("investigation step failed", "err", err)
			}
			if !worked || ctx.Err() != nil {
				break
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// RunOnce claims and runs one investigation. It reports whether there was
// one to run.
func (r *Runner) RunOnce(ctx context.Context) (bool, error) {
	if _, err := r.Jobs.FailExhausted(ctx); err != nil {
		return false, err
	}
	timeout := r.CallTimeout
	if timeout == 0 {
		timeout = 3 * time.Minute
	}
	inv, err := r.Jobs.Claim(ctx, timeout+time.Minute)
	if err != nil || inv == nil {
		return false, err
	}
	log := r.Logger.With("investigation_id", inv.ID, "incident_id", inv.IncidentID, "attempt", inv.Attempts)
	o := r.attempt(ctx, inv, timeout)
	ok, err := r.Jobs.Finish(ctx, inv, o)
	switch {
	case err != nil:
		return true, err
	case !ok:
		log.Warn("investigation lease lost; another worker owns it now")
	case o.Err != nil:
		log.Warn("investigation attempt failed", "err", o.Err, "retryable", Retryable(o.Err))
	case len(o.Problems) > 0:
		log.Warn("investigation report failed validation", "problems", len(o.Problems))
	default:
		log.Info("investigation succeeded", "model", inv.Model, "duration_ms", o.Duration.Milliseconds(),
			"input_tokens", o.InputTokens, "output_tokens", o.OutputTokens, "warnings", len(o.Warnings))
	}
	return true, nil
}

func (r *Runner) attempt(ctx context.Context, inv *Investigation, timeout time.Duration) Outcome {
	e, err := r.Collector.Collect(ctx, inv.IncidentID)
	if err != nil {
		return Outcome{Err: err}
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	start := time.Now()
	res, err := r.Investigator.Investigate(callCtx, e)
	o := Outcome{Evidence: e, Duration: time.Since(start), Err: err, InputTokens: res.InputTokens, OutputTokens: res.OutputTokens, Model: res.Model}
	if err != nil {
		return o
	}
	rep := res.Report
	o.Report = &rep
	o.Problems = Validate(rep, e)
	o.Warnings = CheckNumbers(rep, e)
	return o
}

// StubModel names the Stub investigator in AI_MODEL.
const StubModel = "stub"

// Stub "investigates" by returning the deterministic report, without any
// model call. It exists so tests and keyless demos can exercise the whole
// AI path (queue, worker, validation, UI); its reports are labelled with
// model "stub" and are not AI output.
type Stub struct{}

// Model returns StubModel.
func (Stub) Model() string { return StubModel }

// Investigate returns the deterministic report after a short pause.
func (Stub) Investigate(ctx context.Context, e *Evidence) (Result, error) {
	select {
	case <-ctx.Done():
		return Result{}, ctx.Err()
	case <-time.After(500 * time.Millisecond):
	}
	return Result{Report: Deterministic(e), Model: StubModel}, nil
}
