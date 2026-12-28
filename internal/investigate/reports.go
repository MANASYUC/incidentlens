package investigate

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Reports keeps the evidence-only report of every incident that has ended.
// While an incident is active its report is computed on each view. Once it is
// over the report is saved, because the telemetry behind it soon expires.
type Reports struct {
	Pool      *pgxpool.Pool
	Collector *Collector
	Logger    *slog.Logger
}

// SavedReport is a report as it stood when it was saved.
type SavedReport struct {
	Report   Report
	Evidence *Evidence
	SavedAt  time.Time
}

const (
	// settle leaves time for the last late spans before the report is final.
	settle = 2 * time.Minute
	// saveWithin stops an upgrade from saving empty reports for incidents
	// whose telemetry is already gone.
	saveWithin = 6 * time.Hour
)

// Run saves reports until ctx ends.
func (r *Reports) Run(ctx context.Context) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		if _, err := r.SaveEnded(ctx); err != nil && ctx.Err() == nil {
			r.Logger.Warn("saving reports failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// SaveEnded saves the report of each incident that ended a moment ago and
// has none yet. It returns how many it saved.
func (r *Reports) SaveEnded(ctx context.Context) (int, error) {
	rows, err := r.Pool.Query(ctx, `
		SELECT incident_id FROM incidents i
		WHERE status = 'resolved' AND resolved_at < now() - $1::float8 * interval '1 second'
		  AND resolved_at > now() - $2::float8 * interval '1 second'
		  AND NOT EXISTS (SELECT 1 FROM incident_reports r WHERE r.incident_id = i.incident_id)
		ORDER BY incident_id LIMIT 20`, settle.Seconds(), saveWithin.Seconds())
	if err != nil {
		return 0, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return 0, err
	}
	saved := 0
	var errs []error
	for _, id := range ids {
		if err := r.save(ctx, id); err != nil {
			errs = append(errs, err)
			continue
		}
		saved++
	}
	return saved, errors.Join(errs...)
}

func (r *Reports) save(ctx context.Context, id int64) error {
	e, err := r.Collector.Collect(ctx, id)
	if err != nil {
		return err
	}
	evidence, err := json.Marshal(e)
	if err != nil {
		return err
	}
	report, err := json.Marshal(Deterministic(e))
	if err != nil {
		return err
	}
	_, err = r.Pool.Exec(ctx, `INSERT INTO incident_reports (incident_id, report, evidence) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`,
		id, report, evidence)
	return err
}

// Saved returns an incident's saved report, or nil if there is none.
func (r *Reports) Saved(ctx context.Context, id int64) (*SavedReport, error) {
	var report, evidence []byte
	s := &SavedReport{Evidence: newEvidence()}
	err := r.Pool.QueryRow(ctx, `SELECT report, evidence, saved_at FROM incident_reports WHERE incident_id = $1`, id).
		Scan(&report, &evidence, &s.SavedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return s, errors.Join(json.Unmarshal(report, &s.Report), json.Unmarshal(evidence, s.Evidence))
}
