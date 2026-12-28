package investigate

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/MANASYUC/incidentlens/internal/incidents"
	"github.com/MANASYUC/incidentlens/internal/storage"
)

const (
	MaxErrorGroups = 5    // distinct errors kept
	MaxStackRunes  = 1500 // longer stack traces are cut; the trace page has all of it

	// releaseBefore is how long before the trouble a new version can have
	// started and still be worth pointing at.
	releaseBefore = 30 * time.Minute
)

// ErrorGroup is one distinct error that the code recorded while it handled the
// failing and slow requests, in this service or in one further down. Errors
// that differ only in their numbers and IDs are the same error.
type ErrorGroup struct {
	Service string `json:"service"`
	Type    string `json:"type"`
	Message string `json:"message"`
	// Requests is how many of the examined requests it was seen in.
	Requests   int       `json:"requests"`
	First      time.Time `json:"first"`
	Last       time.Time `json:"last"`
	ExampleID  string    `json:"example_id"` // the span or log that carries it
	TraceID    *string   `json:"trace_id"`
	Stacktrace string    `json:"stacktrace,omitempty"`
}

// Name is the error as a person would write it.
func (g ErrorGroup) Name() string {
	msg := g.Message
	if r := []rune(msg); len(r) > 160 {
		msg = string(r[:160]) + "…"
	}
	switch {
	case g.Type == "":
		return msg
	case msg == "":
		return g.Type
	}
	return g.Type + ": " + msg
}

// Release is a version of an involved service that began to run shortly before
// the trouble.
type Release struct {
	ID       string    `json:"id"`
	Service  string    `json:"service"`
	Version  string    `json:"version"`
	Previous string    `json:"previous"`
	Since    time.Time `json:"since"`
	// Before is how many seconds before the first bad window it started.
	Before float64 `json:"seconds_before"`
	// Bad requests failed or were slow. Both versions are counted from ten
	// windows before the incident to its end.
	Requests         int `json:"requests"`
	Bad              int `json:"bad"`
	PreviousRequests int `json:"previous_requests"`
	PreviousBad      int `json:"previous_bad"`
}

// ReleaseEvidenceID is a stable ID for one version of a service.
func ReleaseEvidenceID(service, version string) string { return "release:" + service + ":" + version }

// exceptions groups the errors recorded in the requests that went wrong. For a
// silent service it takes the service's own last errors.
func (c *Collector) exceptions(ctx context.Context, e *Evidence) error {
	from := e.Incident.FirstWindow
	if e.Silence != nil {
		from = from.Add(-2 * storage.WindowSize)
	}
	rows, err := c.pool.Query(ctx, `
		WITH bad AS (
		    SELECT sp.trace_id FROM spans sp JOIN services sv USING (service_id)
		    WHERE sv.name = $1 AND sp.kind = 'server' AND sp.start_time >= $2 AND sp.start_time < $3
		      AND (sp.status = 'error' OR sp.duration_ms > $4)
		    ORDER BY sp.start_time LIMIT $5
		), seen AS (
		    SELECT x.*, sv.name AS service FROM exceptions x JOIN services sv USING (service_id)
		    WHERE x.trace_id IN (SELECT trace_id FROM bad)
		       OR (sv.name = $1 AND (x.trace_id IS NULL OR $6) AND x.recorded_at >= $2 AND x.recorded_at < $3)
		)
		SELECT service, type, (array_agg(message ORDER BY recorded_at, source_id))[1],
		       count(DISTINCT coalesce(trace_id, source_id)), min(recorded_at), max(recorded_at),
		       (array_agg(source_id  ORDER BY stacktrace = '', recorded_at, source_id))[1],
		       (array_agg(trace_id   ORDER BY stacktrace = '', recorded_at, source_id))[1],
		       (array_agg(stacktrace ORDER BY stacktrace = '', recorded_at, source_id))[1]
		FROM seen
		GROUP BY service, type, regexp_replace(message, '[0-9a-fA-F-]{8,}|[0-9]+', '#', 'g')
		ORDER BY 4 DESC, 5, 1, 2 LIMIT $7`,
		e.Incident.Service, from, e.To, c.rules.MaxP95Ms, MaxBadSpans, e.Silence != nil, MaxErrorGroups)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var g ErrorGroup
		if err := rows.Scan(&g.Service, &g.Type, &g.Message, &g.Requests, &g.First, &g.Last, &g.ExampleID, &g.TraceID, &g.Stacktrace); err != nil {
			return err
		}
		g.Message = cutRunes(g.Message, MaxMessageRunes)
		g.Stacktrace = cutRunes(g.Stacktrace, MaxStackRunes)
		e.Exceptions = append(e.Exceptions, g)
	}
	return rows.Err()
}

func cutRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// troubleStart is when the first bad window began, or when a silent service
// was last heard.
func troubleStart(inc incidents.Incident) time.Time {
	if inc.Kind == incidents.KindSilence {
		return inc.LastWindow.Add(storage.WindowSize)
	}
	return inc.FirstWindow
}

// releases looks for a new version of the service, or of one it blames, that
// began to run just before the trouble.
func (c *Collector) releases(ctx context.Context, e *Evidence) error {
	start := troubleStart(e.Incident)
	names := []string{e.Incident.Service}
	for _, cs := range e.Causes {
		if cs.Where == "dependency" && cs.Instrumented {
			names = append(names, cs.Dependency)
		}
	}
	for _, name := range dedupe(names) {
		// A version that began inside the first bad window still counts: the
		// window is only judged as a whole.
		v, err := c.versionAt(ctx, name, start.Add(storage.WindowSize))
		if err != nil {
			return err
		}
		if name == e.Incident.Service && v != nil {
			e.Version = v.Version
		}
		if v == nil || v.Previous == "" || v.Since.Before(start.Add(-releaseBefore)) {
			continue
		}
		v.ID, v.Before = ReleaseEvidenceID(name, v.Version), max(start.Sub(v.Since).Seconds(), 0)
		if err := c.compareVersions(ctx, e, v); err != nil {
			return err
		}
		e.Releases = append(e.Releases, *v)
	}
	return nil
}

// versionAt finds the version of a service that had been released last at a
// moment, and the one it replaced. It returns nil if the service had not said.
func (c *Collector) versionAt(ctx context.Context, service string, at time.Time) (*Release, error) {
	r := Release{Service: service}
	var previous *string
	err := c.pool.QueryRow(ctx, `
		SELECT v.version, v.since, (
		    SELECT p.version FROM service_versions p
		    WHERE p.service_id = v.service_id AND p.version <> v.version AND p.since < v.since
		    ORDER BY p.since DESC LIMIT 1)
		FROM service_versions v JOIN services sv USING (service_id)
		WHERE sv.name = $1 AND v.since < $2 ORDER BY v.since DESC, v.version LIMIT 1`, service, at).Scan(&r.Version, &r.Since, &previous)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if previous != nil {
		r.Previous = *previous
	}
	return &r, err
}

// compareVersions counts how the new version and the one before it did.
func (c *Collector) compareVersions(ctx context.Context, e *Evidence, r *Release) error {
	return c.pool.QueryRow(ctx, `
		SELECT count(*) FILTER (WHERE sp.version = $2), count(*) FILTER (WHERE sp.version = $2 AND bad),
		       count(*) FILTER (WHERE sp.version = $3), count(*) FILTER (WHERE sp.version = $3 AND bad)
		FROM spans sp JOIN services sv USING (service_id)
		CROSS JOIN LATERAL (SELECT sp.status = 'error' OR sp.duration_ms > $6 AS bad) b
		WHERE sv.name = $1 AND sp.kind = 'server' AND sp.start_time >= $4 AND sp.start_time < $5`,
		r.Service, r.Version, r.Previous, e.Incident.FirstWindow.Add(-BaselineWindows*storage.WindowSize), e.To,
		c.all.For(r.Service).MaxP95Ms).Scan(&r.Requests, &r.Bad, &r.PreviousRequests, &r.PreviousBad)
}

// topError is the error seen in the most requests on one service.
func topError(e *Evidence, service string) *ErrorGroup {
	for i := range e.Exceptions {
		if e.Exceptions[i].Service == service {
			return &e.Exceptions[i]
		}
	}
	return nil
}

func releaseOf(e *Evidence, service string) *Release {
	for i := range e.Releases {
		if e.Releases[i].Service == service {
			return &e.Releases[i]
		}
	}
	return nil
}

// explain adds what the blamed service's own code said, and a release of it
// just before the trouble, to a hypothesis.
func explain(e *Evidence, h *Hypothesis, service string) {
	if g := topError(e, service); g != nil {
		h.Description += fmt.Sprintf(" %s recorded %q in %d of these requests.", service, g.Name(), g.Requests)
		h.EvidenceIDs = append(h.EvidenceIDs, g.ExampleID)
	}
	if r := releaseOf(e, service); r != nil {
		h.Description += fmt.Sprintf(" %s began to run version %s in place of %s, %s.", service, r.Version, r.Previous, r.when())
		if r.Requests > 0 && r.PreviousRequests > 0 {
			h.Description += fmt.Sprintf(" %s of its requests on %s failed or were slow, against %s on %s.",
				incidents.Percent(share(r.Bad, r.Requests)), r.Version, incidents.Percent(share(r.PreviousBad, r.PreviousRequests)), r.Previous)
		}
		h.EvidenceIDs = append(h.EvidenceIDs, r.ID)
	}
}

// when says how long before the trouble a release started.
func (r Release) when() string {
	switch m := int(r.Before / 60); {
	case r.Before == 0:
		return "during the first bad window"
	case m == 0:
		return "less than a minute before the first bad window"
	case m == 1:
		return "1 minute before the first bad window"
	default:
		return fmt.Sprintf("%d minutes before the first bad window", m)
	}
}

// releaseChecks asks a person to compare the versions. Timing makes a release
// a suspect and no more than that.
func releaseChecks(e *Evidence) []string {
	var out []string
	for _, r := range e.Releases {
		out = append(out, fmt.Sprintf("Compare %s %s with %s: it started %s. The timing fits a bad release but does not prove one; going back to %s would show it.",
			r.Service, r.Version, r.Previous, strings.Replace(r.when(), "the first bad window", "the trouble", 1), r.Previous))
	}
	return out
}

func share(n, of int) float64 {
	if of == 0 {
		return 0
	}
	return float64(n) / float64(of)
}
