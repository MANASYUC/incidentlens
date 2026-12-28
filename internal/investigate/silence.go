package investigate

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/MANASYUC/incidentlens/internal/incidents"
	"github.com/MANASYUC/incidentlens/internal/storage"
)

const (
	usualRateOver = 10 * time.Minute // how far back the usual request rate is measured
	silenceMax    = 10 * time.Minute // how long after the last request callers are examined
)

// silenceEnd bounds the telemetry examined for a silence incident.
func silenceEnd(inc incidents.Incident) time.Time {
	end := inc.LastWindow.Add(storage.WindowSize + silenceMax)
	if inc.ResolvedAt != nil && inc.ResolvedAt.Before(end) {
		return *inc.ResolvedAt
	}
	return end
}

// silence collects what can still be known about a service that stopped
// reporting. The service itself says nothing, so the best witnesses are the
// services that call it.
func (c *Collector) silence(ctx context.Context, e *Evidence) error {
	svc, last := e.Incident.Service, e.Incident.LastWindow
	seen := last.Add(storage.WindowSize)
	e.Problem = []string{"silence"}
	s := &Silence{LastSeen: seen, Callers: []string{}, Examples: []SpanExample{}}
	e.Silence = s

	var requests, windows int
	if err := c.pool.QueryRow(ctx, `
		SELECT coalesce(sum(mw.request_count), 0), count(*) FILTER (WHERE mw.window_start = $3)
		FROM metric_windows mw JOIN services sv USING (service_id)
		WHERE sv.name = $1 AND mw.window_start > $2 AND mw.window_start <= $3`, svc, last.Add(-usualRateOver), last).Scan(&requests, &windows); err != nil {
		return err
	}
	s.RequestsPerSec = float64(requests) / usualRateOver.Seconds()
	// Once it reports again the silence is over, and calls it answers after
	// that would only hide the ones that failed.
	var back *time.Time
	if err := c.pool.QueryRow(ctx, `
		SELECT min(mw.window_start) FROM metric_windows mw JOIN services sv USING (service_id)
		WHERE sv.name = $1 AND mw.window_start > $2 AND mw.window_start < $3 AND mw.request_count > 0`, svc, last, e.To).Scan(&back); err != nil {
		return err
	}
	if back != nil {
		e.To = *back
	}
	if windows > 0 {
		s.LastWindow = storage.MetricEvidenceID(svc, last)
	}

	// A silent callee has no server span to name it, so its calls are found by
	// the peer names that led to it while it was still reporting.
	rows, err := c.pool.Query(ctx, `
		WITH peers AS (
		    SELECT $1 AS name
		    UNION
		    SELECT DISTINCT c.peer_service FROM spans x JOIN services sv USING (service_id)
		    JOIN spans c ON c.trace_id = x.trace_id AND c.span_id = x.parent_span_id AND c.kind = 'client'
		    WHERE sv.name = $1 AND x.kind = 'server' AND x.start_time > $2 AND x.start_time < $3 AND c.peer_service IS NOT NULL
		)
		SELECT c.trace_id, c.span_id, c.operation, c.start_time, c.duration_ms, c.status, c.http_status, sv.name,
		       count(*) OVER (), count(*) FILTER (WHERE c.status = 'error') OVER ()
		FROM spans c JOIN services sv USING (service_id)
		WHERE c.kind = 'client' AND c.start_time >= $3 AND c.start_time < $4 AND sv.name <> $1
		  AND c.peer_service IN (SELECT name FROM peers)
		ORDER BY (c.status = 'error') DESC, c.start_time LIMIT 200`,
		svc, last.Add(-2*storage.WindowSize), seen, e.To)
	if err != nil {
		return err
	}
	defer rows.Close()
	callers := map[string]bool{}
	for rows.Next() {
		var x SpanExample
		var id, caller string
		if err := rows.Scan(&x.TraceID, &id, &x.Operation, &x.StartTime, &x.DurationMs, &x.Status, &x.HTTPStatus, &caller,
			&s.CallsSince, &s.FailedSince); err != nil {
			return err
		}
		x.ID = storage.SpanEvidenceID(x.TraceID, id)
		if len(s.Examples) < MaxExampleSpans {
			s.Examples = append(s.Examples, x)
		}
		if !callers[caller] {
			callers[caller] = true
			s.Callers = append(s.Callers, caller)
		}
	}
	return rows.Err()
}

// silenceReport writes the deterministic report about a silent service.
func silenceReport(e *Evidence) Report {
	svc, s := e.Incident.Service, e.Silence
	r := Report{Hypotheses: []Hypothesis{}, RecommendedChecks: []string{}, Limitations: append([]string{}, e.Gaps...)}
	r.ObservedImpact = Statement{
		Text:        fmt.Sprintf("%s was handling about %.1f requests per second, then no request from it was recorded.", svc, s.RequestsPerSec),
		EvidenceIDs: []string{},
	}
	if s.LastWindow != "" {
		r.ObservedImpact.EvidenceIDs = append(r.ObservedImpact.EvidenceIDs, s.LastWindow)
	}
	for _, ri := range e.Related {
		r.ObservedImpact.Text += fmt.Sprintf(" %s has incident #%d over the same period.", ri.Service, ri.IncidentID)
		r.ObservedImpact.EvidenceIDs = append(r.ObservedImpact.EvidenceIDs, ri.ID)
	}

	r.RecommendedChecks = append(r.RecommendedChecks, releaseChecks(e)...)
	if g := topError(e, svc); g != nil {
		r.ObservedImpact.Text += fmt.Sprintf(" The last errors it recorded include %q.", g.Name())
		r.ObservedImpact.EvidenceIDs = append(r.ObservedImpact.EvidenceIDs, g.ExampleID)
	}
	var ids []string
	for _, x := range s.Examples {
		ids = append(ids, x.ID)
	}
	who := strings.Join(s.Callers, ", ")
	failed := 0.0
	if s.CallsSince > 0 {
		failed = float64(s.FailedSince) / float64(s.CallsSince)
	}
	confidence := Medium
	if s.CallsSince >= 20 {
		confidence = High
	}
	reasoning := fmt.Sprintf("%d calls were seen after it went quiet.", s.CallsSince)
	switch {
	case s.CallsSince >= 3 && failed >= 0.5:
		r.Summary = fmt.Sprintf("%s most likely stopped or cannot be reached (%s confidence): %s of the calls to it have failed since it went quiet.", svc, confidence, incidents.Percent(failed))
		r.Hypotheses = append(r.Hypotheses, Hypothesis{Confidence: confidence, EvidenceIDs: ids, Reasoning: reasoning,
			Description: fmt.Sprintf("%s is down or unreachable: %d of %d calls to it from %s failed after its last request.", svc, s.FailedSince, s.CallsSince, who)})
		r.RecommendedChecks = append(r.RecommendedChecks,
			fmt.Sprintf("Check whether %s is running, and read its own output from just before it stopped.", svc),
			fmt.Sprintf("If it is running, check that %s can reach it over the network.", who))
	case s.CallsSince >= 3 && failed <= 0.1:
		r.Summary = fmt.Sprintf("%s most likely still works and only its telemetry stopped (%s confidence): %s of the calls to it have succeeded since.", svc, confidence, incidents.Percent(1-failed))
		r.Hypotheses = append(r.Hypotheses, Hypothesis{Confidence: confidence, EvidenceIDs: ids, Reasoning: reasoning,
			Description: fmt.Sprintf("%s still answers: %d of %d calls to it from %s succeeded after its last recorded request, so its telemetry is what stopped.", svc, s.CallsSince-s.FailedSince, s.CallsSince, who)})
		r.RecommendedChecks = append(r.RecommendedChecks,
			fmt.Sprintf("Check %s's OpenTelemetry settings: the endpoint, the token, and errors from its exporter.", svc),
			fmt.Sprintf("Check for a recent deploy of %s that changed or removed its instrumentation.", svc))
	default:
		r.Inconclusive = true
		r.Summary = fmt.Sprintf("%s stopped reporting. The telemetry does not show whether the service is down or only its telemetry stopped.", svc)
		r.RecommendedChecks = append(r.RecommendedChecks,
			fmt.Sprintf("Check whether %s is running and answering requests.", svc),
			fmt.Sprintf("If it is, check its OpenTelemetry endpoint and token. If %s was retired or renamed, close this incident.", svc))
	}
	return r
}
