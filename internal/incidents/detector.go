package incidents

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/MANASYUC/incidentlens/internal/storage"
)

const (
	// Grace is how long after a window ends before it is judged, so that
	// telemetry still in the queue can land in it first.
	Grace = 15 * time.Second
	// lateGrace is the extra wait for a service whose requests have recently
	// finished after their window was judged. Without it, a dependency that
	// hangs would make every window look healthy first and bad a minute later.
	lateGrace = 60 * time.Second
	// lateFor is how long that extra wait lasts after the last such window.
	lateFor = 10 * time.Minute
	// lookback is how far back windows are judged, and judged again.
	lookback = 15 * time.Minute
)

// Detector evaluates metric windows and maintains health and incidents.
type Detector struct {
	Pool        *pgxpool.Pool
	Rules       Rules
	Environment string
	Logger      *slog.Logger
	Now         func() time.Time // for tests

	// watchingSince is when the detector began its current unbroken run of
	// passes. Silence is only trusted while something was listening.
	watchingSince, lastPass time.Time
	interval                time.Duration
}

// Run evaluates every interval until ctx ends.
func (d *Detector) Run(ctx context.Context, interval time.Duration) {
	d.interval = interval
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
	// After a restart, a database outage or a laptop waking up, silence so
	// far says nothing about the services: nobody was listening.
	if now := d.now(); d.lastPass.IsZero() || now.Sub(d.lastPass) > max(watchGap, 3*d.interval) {
		d.watchingSince = now
	}
	behind, err := d.behind(ctx)
	if err != nil {
		return err
	}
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
		if err := d.evaluate(ctx, s.id, s.name, behind); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", s.name, err))
		}
	}
	if len(errs) == 0 {
		d.lastPass = d.now()
	}
	return errors.Join(errs...)
}

// Kinds of incident.
const (
	KindHealth  = "health"  // errors or latency
	KindSilence = "silence" // the service stopped reporting
)

// Fingerprint identifies "the same problem" for deduplication.
func (d *Detector) Fingerprint(service, kind string) string {
	env := d.Environment
	if env == "" {
		env = "default"
	}
	return env + ":" + service + ":" + kind
}

// latest is the newest incident of one kind on a service. ID is 0 if there
// has never been one.
type latest struct {
	ID         int64
	Status     string
	LastWindow time.Time
}

func (l latest) active() bool { return l.ID != 0 && l.Status != StatusResolved }

func (d *Detector) latest(ctx context.Context, tx pgx.Tx, fingerprint string) (latest, error) {
	var l latest
	err := tx.QueryRow(ctx, `SELECT incident_id, status, last_window FROM incidents WHERE fingerprint = $1
		ORDER BY incident_id DESC LIMIT 1`, fingerprint).Scan(&l.ID, &l.Status, &l.LastWindow)
	if errors.Is(err, pgx.ErrNoRows) {
		return l, nil
	}
	return l, err
}

// judgedWindow is a stored window with the detector's verdict on it.
type judgedWindow struct {
	Window
	rev     time.Time // updated_at
	judged  bool      // some version of it was judged
	current bool      // this version was judged
	verdict Verdict
	reason  string
	// basis is what the verdict was reached on: the window itself, or the
	// quiet windows it was pooled with.
	basis Window
}

func (d *Detector) windows(ctx context.Context, tx pgx.Tx, serviceID int32, from, to time.Time) ([]judgedWindow, error) {
	rows, err := tx.Query(ctx, `
		SELECT window_start, request_count, error_count, p95_ms, updated_at, verdict, coalesce(verdict_reason, ''),
		       coalesce(judged_rev = updated_at, false)
		FROM metric_windows WHERE service_id = $1 AND window_start > $2 AND window_start <= $3
		ORDER BY window_start`, serviceID, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []judgedWindow
	for rows.Next() {
		var w judgedWindow
		var verdict *string
		if err := rows.Scan(&w.Start, &w.RequestCount, &w.ErrorCount, &w.P95Ms, &w.rev, &verdict, &w.reason, &w.current); err != nil {
			return nil, err
		}
		w.verdict, w.judged = parseVerdict(verdict)
		w.basis = w.Window
		out = append(out, w)
	}
	return out, rows.Err()
}

func (d *Detector) evaluate(ctx context.Context, serviceID int32, name string, behind bool) error {
	now := d.now().UTC()
	rules := d.Rules.For(name)
	return pgx.BeginFunc(ctx, d.Pool, func(tx pgx.Tx) error {
		// Lock this service's detector state so two worker processes can't
		// judge the same windows at once.
		if _, err := tx.Exec(ctx, `INSERT INTO service_health (service_id) VALUES ($1) ON CONFLICT DO NOTHING`, serviceID); err != nil {
			return err
		}
		var last, lateUntil *time.Time
		if err := tx.QueryRow(ctx, `SELECT last_window_start, late_until FROM service_health WHERE service_id = $1 FOR UPDATE`, serviceID).
			Scan(&last, &lateUntil); err != nil {
			return err
		}
		fp := d.Fingerprint(name, KindHealth)
		inc, err := d.latest(ctx, tx, fp)
		if err != nil {
			return err
		}

		// Read the windows that have ended (plus grace), going back far enough
		// to judge late changes and, after downtime, everything missed.
		from := now.Add(-lookback)
		if last != nil && last.Before(from) {
			from = *last
		}
		cutoff := now.Add(-storage.WindowSize - Grace)
		if lateUntil != nil && now.Before(*lateUntil) {
			cutoff = cutoff.Add(-lateGrace)
		}
		pool := time.Duration(rules.PoolWindows) * storage.WindowSize
		ws, err := d.windows(ctx, tx, serviceID, from.Add(-pool), cutoff)
		if err != nil {
			return err
		}

		// Start at the first window that is new or has changed. Everything
		// after it is judged again too: a quiet window's verdict depends on
		// the windows before it.
		first := len(ws)
		for i, w := range ws {
			if w.Start.After(from) && !w.current {
				first = i
				break
			}
		}
		st := streak(ws[:first], inc)
		for i := first; i < len(ws); i++ {
			w := &ws[i]
			before, judged := w.verdict, w.judged
			if err := d.judge(ctx, tx, rules, serviceID, ws[:i+1]); err != nil {
				return err
			}
			if judged && before != Unhealthy && w.verdict == Unhealthy {
				until := now.Add(lateFor)
				lateUntil = &until
			}
			if inc.ID != 0 && !w.Start.After(inc.LastWindow) {
				// Already part of an incident. Late requests can only raise its peaks.
				if inc.active() && w.verdict == Unhealthy {
					if err := raisePeaks(ctx, tx, inc.ID, w.basis); err != nil {
						return err
					}
				}
				continue
			}
			var acts []Action
			st, acts = rules.Step(st, w.verdict, w.reason)
			for _, a := range acts {
				if judged {
					a.Message += " (some requests finished late)"
				}
				if inc, err = d.apply(ctx, tx, inc, serviceID, name, fp, a, ws[:i+1]); err != nil {
					return err
				}
			}
		}

		// Health: no recent windows at all means we cannot say it is healthy.
		health, reason := st.Health(), ""
		if n := len(ws); n > 0 {
			last, reason = &ws[n-1].Start, ws[n-1].reason
			if ws[n-1].verdict == Insufficient && health == "healthy" {
				health = "low_traffic"
			}
		}
		var newest *time.Time
		if err := tx.QueryRow(ctx, `SELECT max(window_start) FROM metric_windows WHERE service_id = $1`, serviceID).Scan(&newest); err != nil {
			return err
		}
		if newest != nil {
			quiet, err := d.silence(ctx, tx, serviceID, name, rules, *newest, inc, behind)
			if err != nil {
				return err
			}
			if now.Sub(newest.Add(storage.WindowSize)) > rules.StaleAfter {
				health, reason = "no_data", fmt.Sprintf("no inbound requests for over %s", span(rules.StaleAfter))
			} else if quiet {
				health, reason = "degraded", "it is reporting again after going silent"
			}
		}
		_, err = tx.Exec(ctx, `
			UPDATE service_health SET state = $2, reason = coalesce(nullif($3, ''), reason),
			    consecutive_unhealthy = $4, consecutive_healthy = $5, last_window_start = $6, late_until = $7, updated_at = now()
			WHERE service_id = $1`,
			serviceID, health, reason, st.ConsecutiveUnhealthy, st.ConsecutiveHealthy, last, lateUntil)
		return err
	})
}

// streak is the detector state after ws: the verdicts in a row at its end,
// counting only windows newer than the last incident's bad ones.
func streak(ws []judgedWindow, inc latest) State {
	var st State
	if inc.active() {
		st.Incident = inc.Status
	}
	for i := len(ws) - 1; i >= 0; i-- {
		if inc.ID != 0 && !ws[i].Start.After(inc.LastWindow) {
			break
		}
		switch ws[i].verdict {
		case Unhealthy:
			if st.ConsecutiveHealthy > 0 {
				return st
			}
			st.ConsecutiveUnhealthy++
		case Healthy:
			if st.ConsecutiveUnhealthy > 0 {
				return st
			}
			st.ConsecutiveHealthy++
		}
	}
	return st
}

// judge gives the last window of ws its verdict and stores it.
func (d *Detector) judge(ctx context.Context, tx pgx.Tx, r Rules, serviceID int32, ws []judgedWindow) error {
	w := &ws[len(ws)-1]
	basis, n := w.Window, 1
	// Too few requests to judge: add the quiet windows just before it, until
	// there are enough.
	for i := len(ws) - 2; i >= 0 && basis.RequestCount < r.MinRequests; i-- {
		p := ws[i]
		if p.RequestCount >= r.MinRequests || w.Start.Sub(p.Start) >= time.Duration(r.PoolWindows)*storage.WindowSize {
			break
		}
		basis.Start, n = p.Start, n+1
		basis.RequestCount += p.RequestCount
		basis.ErrorCount += p.ErrorCount
		if p.P95Ms != nil && (basis.P95Ms == nil || *p.P95Ms > *basis.P95Ms) {
			basis.P95Ms = p.P95Ms // an upper bound; made exact below when it matters
		}
	}
	end := w.Start.Add(storage.WindowSize)
	// Percentiles don't add up, and a p95 over a handful of requests can be a
	// single slow one, so near the limit both are counted from the raw spans.
	// With enough requests a high p95 already means at least MinBad slow ones.
	if basis.P95Ms != nil && *basis.P95Ms > r.MaxP95Ms && basis.RequestCount*5 < r.MinBad*100 {
		var stored, slow int
		var p95 *float64
		if err := tx.QueryRow(ctx, `
			SELECT count(*), count(*) FILTER (WHERE duration_ms > $4), percentile_cont(0.95) WITHIN GROUP (ORDER BY duration_ms)
			FROM spans WHERE service_id = $1 AND kind = 'server' AND start_time >= $2 AND start_time < $3`,
			serviceID, basis.Start, end, r.MaxP95Ms).Scan(&stored, &slow, &p95); err != nil {
			return err
		}
		if stored > 0 {
			basis.SlowCount, basis.P95Ms = &slow, p95
		}
	}
	w.basis = basis
	w.verdict, w.reason = r.Classify(basis)
	over := ""
	if n > 1 {
		over = " over " + span(end.Sub(basis.Start)) + ", as traffic is low"
	}
	switch {
	case w.verdict == Insufficient:
		w.reason = fmt.Sprintf("only %s in %s (%d needed to judge)", count(basis.RequestCount, "request"), span(end.Sub(basis.Start)), r.MinRequests)
		if basis.ErrorCount > 0 {
			w.reason += fmt.Sprintf("; %d failed", basis.ErrorCount)
		}
	case w.verdict == Unhealthy && n > 1 && w.ErrorCount == 0 && (w.P95Ms == nil || *w.P95Ms <= r.MaxP95Ms):
		// The problem is all in the windows before this one, which had their
		// say already. Nothing went wrong in this one.
		w.verdict, w.reason = Insufficient, "no new failures, but not enough requests to call it healthy"
	default:
		w.reason += over
	}
	w.judged, w.current = true, true
	_, err := tx.Exec(ctx, `UPDATE metric_windows SET verdict = $3, verdict_reason = $4, judged_rev = $5 WHERE service_id = $1 AND window_start = $2`,
		serviceID, w.Start, w.verdict.String(), w.reason, w.rev)
	return err
}

func raisePeaks(ctx context.Context, tx pgx.Tx, id int64, w Window) error {
	_, err := tx.Exec(ctx, `
		UPDATE incidents SET peak_error_rate = greatest(peak_error_rate, $2), peak_p95_ms = greatest(peak_p95_ms, $3)
		WHERE incident_id = $1`, id, w.ErrorRate(), w.P95Ms) // greatest() ignores NULLs
	return err
}

// apply persists one action decided on the last window of ws, and returns
// the incident as it now stands.
func (d *Detector) apply(ctx context.Context, tx pgx.Tx, inc latest, serviceID int32, name, fp string, a Action, ws []judgedWindow) (latest, error) {
	w := ws[len(ws)-1]
	at := w.Start.Add(storage.WindowSize) // the moment the window's data was complete
	switch a.Kind {
	case "opened":
		// The incident began at the first window of the unhealthy streak,
		// not the window that crossed OpenAfter.
		first, peakER, peakP95 := streakStart(ws, inc)
		err := tx.QueryRow(ctx, `
			INSERT INTO incidents (fingerprint, service_id, kind, status, title, opened_at, updated_at,
			                       first_window, last_window, peak_error_rate, peak_p95_ms)
			VALUES ($1, $2, 'health', 'open', $3, $4, $4, $5, $6, $7, $8)
			RETURNING incident_id`,
			fp, serviceID, name+" degraded", at, first, w.Start, peakER, peakP95).Scan(&inc.ID)
		if err != nil {
			return inc, err
		}
		inc.Status, inc.LastWindow = StatusOpen, w.Start
		d.Logger.Warn("incident opened", "incident_id", inc.ID, "service", name, "reason", a.Message)
	case "unhealthy", "reopened":
		if _, err := tx.Exec(ctx, `UPDATE incidents SET status = 'open', updated_at = $2, last_window = $3 WHERE incident_id = $1`,
			inc.ID, at, w.Start); err != nil {
			return inc, err
		}
		if err := raisePeaks(ctx, tx, inc.ID, w.basis); err != nil {
			return inc, err
		}
		inc.Status, inc.LastWindow = StatusOpen, w.Start
	case "recovering":
		if _, err := tx.Exec(ctx, `UPDATE incidents SET status = 'recovering', updated_at = $2 WHERE incident_id = $1`, inc.ID, at); err != nil {
			return inc, err
		}
		inc.Status = StatusRecovering
	case "resolved":
		if _, err := tx.Exec(ctx, `UPDATE incidents SET status = 'resolved', updated_at = $2, resolved_at = $2 WHERE incident_id = $1`, inc.ID, at); err != nil {
			return inc, err
		}
		inc.Status = StatusResolved
		d.Logger.Info("incident resolved", "incident_id", inc.ID, "service", name)
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO incident_events (incident_id, recorded_at, kind, message, window_start, request_count, error_rate, p95_ms)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		inc.ID, at, a.Kind, a.Message, w.Start, w.basis.RequestCount, w.basis.ErrorRate(), w.basis.P95Ms)
	return inc, err
}

// streakStart walks back from the end of ws and returns the start of the
// unhealthy streak it ends with and the peak error rate and p95 within it.
// Windows with too little traffic don't break the streak, and the ones that
// had failures belong to it.
func streakStart(ws []judgedWindow, prev latest) (time.Time, float64, *float64) {
	w := ws[len(ws)-1]
	first, peakER, peakP95 := w.Start, w.basis.ErrorRate(), w.basis.P95Ms
	for i := len(ws) - 2; i >= 0; i-- {
		p := ws[i]
		if p.verdict == Healthy || (prev.ID != 0 && !p.Start.After(prev.LastWindow)) {
			break
		}
		if p.verdict == Unhealthy {
			first = p.Start
			peakER = max(peakER, p.basis.ErrorRate())
			if p.basis.P95Ms != nil && (peakP95 == nil || *p.basis.P95Ms > *peakP95) {
				peakP95 = p.basis.P95Ms
			}
		} else if p.ErrorCount > 0 {
			first = p.Start
		}
	}
	return first, peakER, peakP95
}

func count(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

// span writes a duration the way a person would: "30 seconds", "2.5 minutes".
func span(d time.Duration) string {
	if d < 2*time.Minute {
		return count(int(d.Seconds()), "second")
	}
	return strconv.FormatFloat(float64(d/(30*time.Second))/2, 'f', -1, 64) + " minutes"
}
