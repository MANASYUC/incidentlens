package incidents

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/MANASYUC/incidentlens/internal/storage"
)

// Grace is how long after a window ends before it is judged, so that
// telemetry still in the queue can land in it first.
const Grace = 15 * time.Second

// Detector evaluates metric windows and maintains health and incidents.
type Detector struct {
	Pool        *pgxpool.Pool
	Rules       Rules
	Environment string
	Logger      *slog.Logger
	Now         func() time.Time // for tests
}

// Run evaluates every interval until ctx ends.
func (d *Detector) Run(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		if err := d.EvaluateAll(ctx); err != nil && ctx.Err() == nil {
			d.Logger.Warn("detector pass failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (d *Detector) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

// EvaluateAll judges new windows for every service that has metrics.
func (d *Detector) EvaluateAll(ctx context.Context) error {
	rows, err := d.Pool.Query(ctx, `
		SELECT sv.service_id, sv.name FROM services sv
		WHERE EXISTS (SELECT 1 FROM metric_windows mw WHERE mw.service_id = sv.service_id)
		ORDER BY sv.service_id`)
	if err != nil {
		return err
	}
	type svc struct {
		id   int32
		name string
	}
	var svcs []svc
	for rows.Next() {
		var s svc
		if err := rows.Scan(&s.id, &s.name); err != nil {
			rows.Close()
			return err
		}
		svcs = append(svcs, s)
	}
	rows.Close()
	var errs []error
	for _, s := range svcs {
		if err := d.evaluate(ctx, s.id, s.name); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", s.name, err))
		}
	}
	return errors.Join(errs...)
}

// Fingerprint identifies "the same problem" for deduplication.
func (d *Detector) Fingerprint(service string) string {
	env := d.Environment
	if env == "" {
		env = "default"
	}
	return env + ":" + service + ":health"
}

func (d *Detector) evaluate(ctx context.Context, serviceID int32, name string) error {
	now := d.now().UTC()
	return pgx.BeginFunc(ctx, d.Pool, func(tx pgx.Tx) error {
		// Lock this service's detector state so two worker processes can't
		// judge the same windows at once.
		if _, err := tx.Exec(ctx, `INSERT INTO service_health (service_id) VALUES ($1) ON CONFLICT DO NOTHING`, serviceID); err != nil {
			return err
		}
		var st State
		var last *time.Time
		if err := tx.QueryRow(ctx, `
			SELECT consecutive_unhealthy, consecutive_healthy, last_window_start
			FROM service_health WHERE service_id = $1 FOR UPDATE`, serviceID,
		).Scan(&st.ConsecutiveUnhealthy, &st.ConsecutiveHealthy, &last); err != nil {
			return err
		}
		fp := d.Fingerprint(name)
		var incID int64
		err := tx.QueryRow(ctx, `SELECT incident_id, status FROM incidents WHERE fingerprint = $1 AND status <> 'resolved'`, fp).
			Scan(&incID, &st.Incident)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}

		// Judge windows that have ended (plus grace) and were not judged yet.
		// On first sight of a service, start 10 minutes back, not at the dawn of time.
		// (Strictly after last: Postgres keeps microseconds, so last+1ns
		// would round back to last.)
		from := now.Add(-10*time.Minute - time.Microsecond)
		if last != nil {
			from = *last
		}
		cutoff := now.Add(-storage.WindowSize - Grace)
		rows, err := tx.Query(ctx, `
			SELECT window_start, request_count, error_count, p95_ms FROM metric_windows
			WHERE service_id = $1 AND window_start > $2 AND window_start <= $3
			ORDER BY window_start`, serviceID, from, cutoff)
		if err != nil {
			return err
		}
		var windows []Window
		for rows.Next() {
			var w Window
			if err := rows.Scan(&w.Start, &w.RequestCount, &w.ErrorCount, &w.P95Ms); err != nil {
				rows.Close()
				return err
			}
			windows = append(windows, w)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}

		reason := ""
		for _, w := range windows {
			v, why := d.Rules.Classify(w)
			if v != Insufficient {
				reason = why
			}
			var acts []Action
			st, acts = d.Rules.Step(st, v, why)
			for _, a := range acts {
				if incID, err = d.apply(ctx, tx, incID, serviceID, name, fp, a, w); err != nil {
					return err
				}
			}
			last = &w.Start
		}

		// Health: no recent windows at all means we cannot say it is healthy.
		health := st.Health()
		var newest *time.Time
		if err := tx.QueryRow(ctx, `SELECT max(window_start) FROM metric_windows WHERE service_id = $1`, serviceID).Scan(&newest); err != nil {
			return err
		}
		if newest == nil || now.Sub(newest.Add(storage.WindowSize)) > d.Rules.StaleAfter {
			health, reason = "no_data", fmt.Sprintf("no inbound requests seen for over %s", d.Rules.StaleAfter)
		}
		_, err = tx.Exec(ctx, `
			UPDATE service_health SET state = $2, reason = coalesce(nullif($3, ''), reason),
			    consecutive_unhealthy = $4, consecutive_healthy = $5, last_window_start = $6, updated_at = now()
			WHERE service_id = $1`,
			serviceID, health, reason, st.ConsecutiveUnhealthy, st.ConsecutiveHealthy, last)
		return err
	})
}

// apply persists one action. It returns the active incident ID (0 after resolve).
func (d *Detector) apply(ctx context.Context, tx pgx.Tx, incID int64, serviceID int32, name, fp string, a Action, w Window) (int64, error) {
	at := w.Start.Add(storage.WindowSize) // the moment the window's data was complete
	er := w.ErrorRate()
	switch a.Kind {
	case "opened":
		// The incident began at the first window of the unhealthy streak,
		// not the window that crossed OpenAfter.
		first, peakER, peakP95, err := d.streakStart(ctx, tx, serviceID, w)
		if err != nil {
			return 0, err
		}
		err = tx.QueryRow(ctx, `
			INSERT INTO incidents (fingerprint, service_id, status, title, opened_at, updated_at,
			                       first_window, last_window, peak_error_rate, peak_p95_ms)
			VALUES ($1, $2, 'open', $3, $4, $4, $5, $6, $7, $8)
			RETURNING incident_id`,
			fp, serviceID, name+" degraded", at, first, w.Start, peakER, peakP95).Scan(&incID)
		if err != nil {
			return 0, err
		}
		d.Logger.Warn("incident opened", "incident_id", incID, "service", name, "reason", a.Message)
	case "unhealthy", "reopened":
		status := "open"
		if _, err := tx.Exec(ctx, `
			UPDATE incidents SET status = $2, updated_at = $3, last_window = $4,
			    peak_error_rate = greatest(peak_error_rate, $5),
			    peak_p95_ms = CASE WHEN $6::float8 IS NULL THEN peak_p95_ms ELSE greatest(coalesce(peak_p95_ms, 0), $6) END
			WHERE incident_id = $1`, incID, status, at, w.Start, er, w.P95Ms); err != nil {
			return 0, err
		}
	case "recovering":
		if _, err := tx.Exec(ctx, `UPDATE incidents SET status = 'recovering', updated_at = $2 WHERE incident_id = $1`, incID, at); err != nil {
			return 0, err
		}
	case "resolved":
		if _, err := tx.Exec(ctx, `UPDATE incidents SET status = 'resolved', updated_at = $2, resolved_at = $2 WHERE incident_id = $1`, incID, at); err != nil {
			return 0, err
		}
		d.Logger.Info("incident resolved", "incident_id", incID, "service", name)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO incident_events (incident_id, recorded_at, kind, message, window_start, request_count, error_rate, p95_ms)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		incID, at, a.Kind, a.Message, w.Start, w.RequestCount, er, w.P95Ms); err != nil {
		return 0, err
	}
	if a.Kind == "resolved" {
		return 0, nil
	}
	return incID, nil
}

// streakStart walks back from w over the service's windows and returns the
// start of the unhealthy streak w ends (insufficient windows don't break it)
// and the peak error rate and p95 within it.
func (d *Detector) streakStart(ctx context.Context, tx pgx.Tx, serviceID int32, w Window) (time.Time, float64, *float64, error) {
	first, peakER, peakP95 := w.Start, w.ErrorRate(), w.P95Ms
	rows, err := tx.Query(ctx, `
		SELECT window_start, request_count, error_count, p95_ms FROM metric_windows
		WHERE service_id = $1 AND window_start < $2
		ORDER BY window_start DESC LIMIT 40`, serviceID, w.Start)
	if err != nil {
		return first, peakER, peakP95, err
	}
	defer rows.Close()
	for rows.Next() {
		var p Window
		if err := rows.Scan(&p.Start, &p.RequestCount, &p.ErrorCount, &p.P95Ms); err != nil {
			return first, peakER, peakP95, err
		}
		v, _ := d.Rules.Classify(p)
		if v == Healthy {
			break
		}
		if v == Unhealthy {
			first = p.Start
			peakER = max(peakER, p.ErrorRate())
			if p.P95Ms != nil && (peakP95 == nil || *p.P95Ms > *peakP95) {
				peakP95 = p.P95Ms
			}
		}
	}
	return first, peakER, peakP95, rows.Err()
}
