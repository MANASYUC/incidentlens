package incidents

import (
	"context"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/MANASYUC/incidentlens/internal/storage"
)

const (
	// watchGap is the longest pause between two detector passes that still
	// counts as watching without a break.
	watchGap = 90 * time.Second
	// steadyWindows is how many windows are read to learn a service's usual
	// rate. At least half must have had traffic, so a one-off burst (a smoke
	// test, a script) is never missed when it ends.
	steadyWindows = 20
	// maxBacklog is how old the oldest unprocessed batch may be. Beyond it,
	// "no telemetry" may only mean it has not been read yet.
	maxBacklog = 30 * time.Second
)

// behind reports whether accepted telemetry is still waiting to be stored.
func (d *Detector) behind(ctx context.Context) (bool, error) {
	var b bool
	err := d.Pool.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM telemetry_jobs WHERE state = 'pending' AND created_at < now() - $1::float8 * interval '1 second')
		    OR EXISTS (SELECT 1 FROM telemetry_jobs WHERE state = 'running' AND created_at < now() - $1::float8 * interval '1 second')`,
		maxBacklog.Seconds()).Scan(&b)
	return b, err
}

// silence opens an incident when a service with steady traffic stops
// reporting, and closes it once the service has reported for ResolveAfter
// windows. How long it waits depends on the traffic: until SilentAfter
// requests are missing at the usual rate, so a quiet service is not blamed for
// an ordinary pause. It reports whether a silence incident is still open.
func (d *Detector) silence(ctx context.Context, tx pgx.Tx, serviceID int32, name string, r Rules, newest time.Time, health latest, behind bool) (bool, error) {
	now := d.now().UTC()
	fp := d.Fingerprint(name, KindSilence)
	inc, err := d.latest(ctx, tx, fp)
	if err != nil {
		return false, err
	}
	event := func(id int64, kind, msg string, window time.Time) error {
		_, err := tx.Exec(ctx, `INSERT INTO incident_events (incident_id, recorded_at, kind, message, window_start) VALUES ($1, $2, $3, $4, $5)`,
			id, now, kind, msg, window)
		return err
	}

	if inc.active() && newest.After(inc.LastWindow) {
		var back int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM metric_windows WHERE service_id = $1 AND window_start > $2`,
			serviceID, inc.LastWindow).Scan(&back); err != nil {
			return true, err
		}
		if back >= r.ResolveAfter {
			if _, err := tx.Exec(ctx, `UPDATE incidents SET status = 'resolved', updated_at = $2, resolved_at = $2 WHERE incident_id = $1`, inc.ID, now); err != nil {
				return true, err
			}
			d.Logger.Info("incident resolved", "incident_id", inc.ID, "service", name)
			return false, event(inc.ID, "resolved", fmt.Sprintf("reporting again for %d windows", back), newest)
		}
		if inc.Status == StatusOpen {
			if _, err := tx.Exec(ctx, `UPDATE incidents SET status = 'recovering', updated_at = $2 WHERE incident_id = $1`, inc.ID, now); err != nil {
				return true, err
			}
			return true, event(inc.ID, "recovering", "telemetry is arriving again", newest)
		}
		return true, nil
	}

	quietSince := newest.Add(storage.WindowSize)
	if d.watchingSince.After(quietSince) {
		quietSince = d.watchingSince
	}
	quiet := now.Sub(quietSince)
	if behind || quiet < r.StaleAfter || (inc.ID != 0 && !newest.After(inc.LastWindow)) {
		return inc.active(), nil
	}
	var windows, requests int
	if err := tx.QueryRow(ctx, `SELECT count(*), coalesce(sum(request_count), 0) FROM metric_windows
		WHERE service_id = $1 AND window_start > $2 AND window_start <= $3`,
		serviceID, newest.Add(-steadyWindows*storage.WindowSize), newest).Scan(&windows, &requests); err != nil {
		return false, err
	}
	perWindow := float64(requests) / steadyWindows
	missing := perWindow * float64(quiet) / float64(storage.WindowSize)
	if windows < steadyWindows/2 || missing < r.SilentAfter {
		return false, nil
	}
	msg := fmt.Sprintf("no requests for %s, where about %.0f were expected", span(quiet.Truncate(30*time.Second)), math.Round(missing))

	// Already in trouble: this is the next chapter of that incident. It is
	// said once, and not again as a new incident after someone closes that one.
	var told bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM incident_events e JOIN incidents i USING (incident_id)
		WHERE i.service_id = $1 AND e.kind = 'silent' AND e.window_start = $2)`, serviceID, newest).Scan(&told); err != nil || told {
		return false, err
	}
	if health.active() {
		return false, event(health.ID, "silent", msg, newest)
	}
	if err := tx.QueryRow(ctx, `
		INSERT INTO incidents (fingerprint, service_id, kind, status, title, opened_at, updated_at, first_window, last_window)
		VALUES ($1, $2, 'silence', 'open', $3, $4, $4, $5, $5) RETURNING incident_id`,
		fp, serviceID, name+" stopped reporting", now, newest).Scan(&inc.ID); err != nil {
		return false, err
	}
	d.Logger.Warn("incident opened", "incident_id", inc.ID, "service", name, "reason", msg)
	return true, event(inc.ID, "opened", msg, newest)
}
