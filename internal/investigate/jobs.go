package investigate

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

// ErrNoInvestigation is returned for an unknown investigation.
var ErrNoInvestigation = errors.New("investigation not found")

// ErrDailyLimit means the cap on investigations per 24 hours is reached.
var ErrDailyLimit = errors.New("daily investigation limit reached")

// Investigation is one AI investigation request and its outcome.
type Investigation struct {
	ID           int64      `json:"investigation_id"`
	IncidentID   int64      `json:"incident_id"`
	State        string     `json:"state"`
	Attempts     int        `json:"attempts"`
	Model        string     `json:"model"`
	Report       *Report    `json:"report"`
	Problems     []Problem  `json:"problems"`
	Warnings     []Problem  `json:"warnings"`
	Error        *string    `json:"error"`
	InputTokens  *int       `json:"input_tokens"`
	OutputTokens *int       `json:"output_tokens"`
	DurationMs   *int       `json:"duration_ms"`
	CreatedAt    time.Time  `json:"created_at"`
	StartedAt    *time.Time `json:"started_at"`
	FinishedAt   *time.Time `json:"finished_at"`
	// Evidence is the bundle the model was given. Only Get fills it.
	Evidence *Evidence `json:"evidence,omitempty"`

	leaseToken  uuid.UUID
	maxAttempts int
}

// Jobs stores investigations as durable jobs, claimed with the same lease
// pattern as telemetry jobs.
type Jobs struct{ pool *pgxpool.Pool }

// NewJobs returns a Jobs store.
func NewJobs(pool *pgxpool.Pool) *Jobs { return &Jobs{pool: pool} }

const invCols = `investigation_id, incident_id, state, attempts, model, report, problems, warnings, error,
	input_tokens, output_tokens, duration_ms, created_at, started_at, finished_at`

func scanInv(row pgx.Row, extra ...any) (*Investigation, error) {
	var i Investigation
	var report, problems, warnings []byte
	dest := append([]any{&i.ID, &i.IncidentID, &i.State, &i.Attempts, &i.Model, &report, &problems, &warnings, &i.Error,
		&i.InputTokens, &i.OutputTokens, &i.DurationMs, &i.CreatedAt, &i.StartedAt, &i.FinishedAt}, extra...)
	if err := row.Scan(dest...); err != nil {
		return nil, err
	}
	if len(report) > 0 {
		i.Report = &Report{}
		if err := json.Unmarshal(report, i.Report); err != nil {
			return nil, err
		}
	}
	i.Problems, i.Warnings = []Problem{}, []Problem{}
	if len(problems) > 0 {
		_ = json.Unmarshal(problems, &i.Problems)
	}
	if len(warnings) > 0 {
		_ = json.Unmarshal(warnings, &i.Warnings)
	}
	return &i, nil
}

// Request queues an investigation of an incident. If one is already queued
// or running for it, that one is returned with created false, so repeated
// clicks never pay for duplicate model calls. dailyLimit caps how many are
// started per 24 hours across all incidents (0 means no cap); requests
// racing for the last place can exceed it by a few, which is acceptable for
// a spending guard.
func (j *Jobs) Request(ctx context.Context, incidentID int64, model string, dailyLimit int) (*Investigation, bool, error) {
	inv, err := scanInv(j.pool.QueryRow(ctx, `
		INSERT INTO investigations (incident_id, model)
		SELECT $1, $2 WHERE $3 = 0
		    OR (SELECT count(*) FROM investigations WHERE created_at > now() - interval '24 hours') < $3
		RETURNING `+invCols, incidentID, model, dailyLimit))
	var pgErr *pgconn.PgError
	overLimit := errors.Is(err, pgx.ErrNoRows)
	alreadyActive := errors.As(err, &pgErr) && pgErr.Code == "23505" // one active per incident
	if !overLimit && !alreadyActive {
		return inv, err == nil, err
	}
	inv, err = scanInv(j.pool.QueryRow(ctx, `
		SELECT `+invCols+` FROM investigations WHERE incident_id = $1 AND state IN ('pending', 'running')`, incidentID))
	if overLimit && errors.Is(err, pgx.ErrNoRows) {
		return nil, false, ErrDailyLimit
	}
	return inv, false, err
}

// List returns an incident's investigations, newest first.
func (j *Jobs) List(ctx context.Context, incidentID int64, limit int) ([]Investigation, error) {
	rows, err := j.pool.Query(ctx, `SELECT `+invCols+` FROM investigations WHERE incident_id = $1
		ORDER BY created_at DESC, investigation_id DESC LIMIT $2`, incidentID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Investigation{}
	for rows.Next() {
		inv, err := scanInv(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *inv)
	}
	return out, rows.Err()
}

// Get returns one investigation with the evidence it was given.
func (j *Jobs) Get(ctx context.Context, id int64) (*Investigation, error) {
	var ev []byte
	inv, err := scanInv(j.pool.QueryRow(ctx, `SELECT `+invCols+`, evidence FROM investigations WHERE investigation_id = $1`, id), &ev)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNoInvestigation
	}
	if err != nil {
		return nil, err
	}
	if len(ev) > 0 {
		inv.Evidence = newEvidence()
		if err := json.Unmarshal(ev, inv.Evidence); err != nil {
			return nil, err
		}
	}
	return inv, nil
}

// Claim leases the oldest runnable investigation, or returns nil. A lease
// that expired (a worker died mid-call) makes the job claimable again.
func (j *Jobs) Claim(ctx context.Context, lease time.Duration) (*Investigation, error) {
	token := uuid.New()
	var extraMax int
	inv, err := scanInv(j.pool.QueryRow(ctx, `
		UPDATE investigations SET state = 'running', attempts = attempts + 1, lease_token = $1,
		    lease_expires_at = now() + $2::float8 * interval '1 second', started_at = coalesce(started_at, now())
		WHERE investigation_id = (
		    SELECT investigation_id FROM investigations
		    WHERE (state = 'pending' AND available_at <= now())
		       OR (state = 'running' AND lease_expires_at < now() AND attempts < max_attempts)
		    ORDER BY available_at LIMIT 1 FOR UPDATE SKIP LOCKED
		)
		RETURNING `+invCols+`, max_attempts`, token, lease.Seconds()), &extraMax)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("claim investigation: %w", err)
	}
	inv.leaseToken, inv.maxAttempts = token, extraMax
	return inv, nil
}

// Outcome is what an attempt produced.
type Outcome struct {
	Evidence     *Evidence
	Report       *Report
	Problems     []Problem
	Warnings     []Problem
	Err          error
	InputTokens  int
	OutputTokens int
	Duration     time.Duration
	Model        string
}

// Finish records an attempt. A retryable error with attempts left puts the
// job back with backoff; anything else is final. It reports whether the
// lease was still held; a lost lease means another worker owns the job.
func (j *Jobs) Finish(ctx context.Context, inv *Investigation, o Outcome) (bool, error) {
	state := "succeeded"
	var errText *string
	if o.Err != nil {
		s := o.Err.Error()
		errText = &s
		state = "failed"
		if Retryable(o.Err) && inv.Attempts < inv.maxAttempts {
			state = "pending"
		}
	} else if len(o.Problems) > 0 {
		s := "the report failed validation against its evidence"
		errText, state = &s, "failed"
	}
	ev, _ := json.Marshal(o.Evidence)
	var report []byte
	if o.Report != nil {
		report, _ = json.Marshal(o.Report)
	}
	problems, _ := json.Marshal(nonNil(o.Problems))
	warnings, _ := json.Marshal(nonNil(o.Warnings))
	backoff := time.Duration(1<<inv.Attempts) * 5 * time.Second
	tag, err := j.pool.Exec(ctx, `
		UPDATE investigations SET state = $3, evidence = $4, report = $5, problems = $6, warnings = $7, error = $8,
		    input_tokens = nullif($9, 0), output_tokens = nullif($10, 0), duration_ms = $11,
		    available_at = now() + $12::float8 * interval '1 second',
		    finished_at = CASE WHEN $3 IN ('succeeded', 'failed') THEN now() END,
		    lease_token = NULL, lease_expires_at = NULL, model = coalesce(nullif($13, ''), model)
		WHERE investigation_id = $1 AND lease_token = $2`,
		inv.ID, inv.leaseToken, state, nullJSON(ev), nullJSON(report), problems, warnings, errText,
		o.InputTokens, o.OutputTokens, o.Duration.Milliseconds(), backoff.Seconds(), o.Model)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// FailExhausted ends running jobs whose lease expired after their last
// attempt, so they don't stay "running" forever.
func (j *Jobs) FailExhausted(ctx context.Context) (int64, error) {
	tag, err := j.pool.Exec(ctx, `
		UPDATE investigations SET state = 'failed', error = 'the worker stopped responding on every attempt',
		    finished_at = now(), lease_token = NULL, lease_expires_at = NULL
		WHERE state = 'running' AND lease_expires_at < now() AND attempts >= max_attempts`)
	return tag.RowsAffected(), err
}

func nonNil(p []Problem) []Problem {
	if p == nil {
		return []Problem{}
	}
	return p
}

func nullJSON(b []byte) []byte {
	if len(b) == 0 || string(b) == "null" {
		return nil
	}
	return b
}
