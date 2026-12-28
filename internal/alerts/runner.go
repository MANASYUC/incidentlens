package alerts

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/MANASYUC/incidentlens/internal/investigate"
)

const (
	// maxAttempts and firstRetry spread the attempts over about half an
	// hour. After that the news is old, and the dashboard shows the failure.
	maxAttempts = 8
	firstRetry  = 15 * time.Second
	lease       = time.Minute // longer than an attempt can take
	interval    = 3 * time.Second
)

// Runner sends alerts. Several workers can run one each.
type Runner struct {
	Pool    *pgxpool.Pool
	Targets []Target
	// Environments limits alerts to these. Empty means all of them.
	Environments []string
	// DashboardURL is where people open the dashboard, for the links.
	DashboardURL string
	Collector    *investigate.Collector
	Logger       *slog.Logger
}

// Register records the configured addresses and retires the others. An
// address that is new, or back after it was taken away, hears about what
// happens from now on.
func (r *Runner) Register(ctx context.Context) error {
	return pgx.BeginFunc(ctx, r.Pool, func(tx pgx.Tx) error {
		ids := []string{}
		for _, t := range r.Targets {
			ids = append(ids, t.ID)
			if _, err := tx.Exec(ctx, `
				INSERT INTO alert_targets (target_id, kind, host, after_event_id)
				SELECT $1, $2, $3, coalesce(max(event_id), 0) FROM incident_events
				ON CONFLICT (target_id) DO UPDATE SET active = true, added_at = now(), after_event_id = excluded.after_event_id
				WHERE NOT alert_targets.active`, t.ID, t.Kind, t.Host); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `UPDATE alert_targets SET active = false WHERE active AND target_id <> ALL($1)`, ids)
		return err
	})
}

// Run sends alerts until ctx ends. Each address has a loop of its own.
func (r *Runner) Run(ctx context.Context) {
	for r.try(ctx, "registering alert addresses failed", func() error { return r.Register(ctx) }) != nil {
		if !sleep(ctx, interval) {
			return
		}
	}
	var wg sync.WaitGroup
	for _, t := range r.Targets {
		wg.Go(func() {
			for {
				_ = r.try(ctx, "sending alerts failed", func() error { return r.pass(ctx, t) })
				if !sleep(ctx, interval) {
					return
				}
			}
		})
	}
	wg.Wait()
}

func (r *Runner) try(ctx context.Context, msg string, f func() error) error {
	err := f()
	if err != nil && ctx.Err() == nil {
		r.Logger.Warn(msg, "err", err)
	}
	return err
}

func sleep(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

// pass queues what has happened since the last pass and sends what is due.
func (r *Runner) pass(ctx context.Context, t Target) error {
	// Only the start and the end are news. An hour of "still unhealthy" and a
	// recovery that did not last are on the incident's page.
	if _, err := r.Pool.Exec(ctx, `
		INSERT INTO alerts (target_id, kind, event_id, incident_id)
		SELECT t.target_id, e.kind, e.event_id, e.incident_id
		FROM incident_events e JOIN incidents USING (incident_id) JOIN services s USING (service_id) CROSS JOIN alert_targets t
		WHERE t.target_id = $1 AND e.kind IN ('opened', 'resolved', 'closed')
		  AND e.event_id > t.after_event_id AND e.recorded_at > now() - interval '1 hour'
		  AND (cardinality($2::text[]) = 0 OR coalesce(nullif(split_part(s.name, '@', 2), ''), 'production') = ANY($2))
		  AND NOT EXISTS (SELECT 1 FROM alerts a WHERE a.event_id = e.event_id AND a.target_id = t.target_id)
		ORDER BY e.event_id
		ON CONFLICT DO NOTHING`, t.ID, append([]string{}, r.Environments...)); err != nil {
		return err
	}
	for {
		sent, err := r.next(ctx, t)
		if err != nil || !sent {
			return err
		}
	}
}

// next makes one attempt at the oldest alert that is due. It reports whether
// there was one.
func (r *Runner) next(ctx context.Context, t Target) (bool, error) {
	var (
		token    = uuid.New()
		id       int64
		m        Message
		incident *int64
		event    *int64
		attempts int
	)
	// An incident's end waits until its beginning has been sent or given up.
	err := r.Pool.QueryRow(ctx, `
		UPDATE alerts SET attempts = attempts + 1, lease_token = $2, lease_expires_at = now() + $3::float8 * interval '1 second'
		WHERE alert_id = (
		    SELECT a.alert_id FROM alerts a
		    WHERE a.target_id = $1 AND a.state = 'pending' AND a.available_at <= now()
		      AND (a.lease_expires_at IS NULL OR a.lease_expires_at < now())
		      AND NOT EXISTS (SELECT 1 FROM alerts b WHERE b.target_id = a.target_id AND b.incident_id = a.incident_id
		                      AND b.state = 'pending' AND b.alert_id < a.alert_id)
		    ORDER BY a.alert_id LIMIT 1 FOR UPDATE SKIP LOCKED
		)
		RETURNING alert_id, message_id::text, kind, created_at, incident_id, event_id, attempts`,
		t.ID, token, lease.Seconds()).Scan(&id, &m.ID, &m.Kind, &m.Time, &incident, &event, &attempts)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	work, cancel := context.WithTimeout(ctx, lease-5*time.Second)
	defer cancel()
	var e *sendError
	if incident != nil {
		if err := r.describe(work, &m, *incident, *event); err != nil {
			r.Logger.Warn("reading an incident for its alert failed", "incident_id", *incident, "err", err)
			e = &sendError{msg: "the incident could not be read"}
		}
	}
	if e == nil {
		e = send(work, t, m)
	}

	state, wait, text := "sent", time.Duration(0), (*string)(nil)
	if e != nil {
		state, text = "pending", &e.msg
		wait = max(firstRetry<<(attempts-1), e.after)
		if e.final || attempts >= maxAttempts {
			state = "failed"
		}
		r.Logger.Warn("alert not delivered", "alert_id", id, "target", t, "attempt", attempts, "state", state, "err", e.msg)
	} else {
		r.Logger.Info("alert sent", "alert_id", id, "target", t, "kind", m.Kind)
	}
	_, err = r.Pool.Exec(ctx, `
		UPDATE alerts SET state = $3, error = $4, available_at = now() + $5::float8 * interval '1 second',
		    sent_at = CASE WHEN $3 = 'sent' THEN now() END, lease_token = NULL, lease_expires_at = NULL
		WHERE alert_id = $1 AND lease_token = $2`, id, token, state, text, wait.Seconds())
	return true, err
}

// describe fills in what is known about the incident at this moment.
func (r *Runner) describe(ctx context.Context, m *Message, incident, event int64) error {
	if err := r.Pool.QueryRow(ctx, `SELECT recorded_at, message FROM incident_events WHERE event_id = $1`, event).Scan(&m.Time, &m.Detail); err != nil {
		return err
	}
	e, err := r.Collector.Collect(ctx, incident)
	if err != nil {
		return err
	}
	m.Incident = &e.Incident
	m.Summary = investigate.Deterministic(e).Summary
	if r.DashboardURL != "" {
		m.Link = strings.TrimSuffix(r.DashboardURL, "/") + "/#/incidents/" + strconv.FormatInt(incident, 10)
	}
	return nil
}
