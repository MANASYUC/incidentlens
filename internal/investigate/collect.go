package investigate

import (
	"context"
	"sort"
	"strconv"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/MANASYUC/incidentlens/internal/incidents"
	"github.com/MANASYUC/incidentlens/internal/storage"
)

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// Collector reads an incident's evidence from Postgres.
type Collector struct {
	pool      *pgxpool.Pool
	incidents *incidents.Store
	rules     incidents.Rules // as they apply to the incident's service
	all       incidents.Rules
}

// NewCollector returns a Collector judging "slow" and "unhealthy" with rules.
func NewCollector(pool *pgxpool.Pool, rules incidents.Rules) *Collector {
	return &Collector{pool: pool, incidents: incidents.NewStore(pool), rules: rules, all: rules}
}

// Collect builds the evidence bundle for one incident. It returns
// incidents.ErrNotFound for an unknown incident.
func (c *Collector) Collect(ctx context.Context, incidentID int64) (*Evidence, error) {
	d, err := c.incidents.Get(ctx, incidentID)
	if err != nil {
		return nil, err
	}
	inc := d.Incident
	c = &Collector{pool: c.pool, incidents: c.incidents, rules: c.rules.For(inc.Service), all: c.all}
	e := &Evidence{
		Incident: inc,
		From:     inc.FirstWindow.Add(-storage.WindowSize),
		To:       inc.LastWindow.Add(2 * storage.WindowSize),
		Rules:    RuleSummary{MaxErrorRate: c.rules.MaxErrorRate, MaxP95Ms: c.rules.MaxP95Ms},
		Baseline: Baseline{IDs: []string{}},
		Problem:  []string{}, Causes: []Cause{}, Logs: []LogGroup{}, Windows: []MetricWindow{},
		Dependencies: []Dependency{}, Callers: []Dependency{}, Related: []RelatedIncident{}, Gaps: []string{},
		Exceptions: []ErrorGroup{}, Releases: []Release{},
	}
	steps := []func(context.Context, *Evidence) error{
		c.metrics, c.causes, c.exceptions, c.releases, c.logs, c.dependencies,
	}
	if inc.Kind == incidents.KindSilence {
		e.To = silenceEnd(inc)
		steps = []func(context.Context, *Evidence) error{c.silence, c.exceptions, c.releases, c.logs, c.dependencies}
	}
	for _, step := range steps {
		if err := step(ctx, e); err != nil {
			return nil, err
		}
	}
	c.related(e, d.Related)
	e.Gaps = append(e.Gaps, gaps(e)...)
	return e, nil
}

// metrics reads the baseline windows before the incident and the windows
// it covers.
func (c *Collector) metrics(ctx context.Context, e *Evidence) error {
	rows, err := c.pool.Query(ctx, `
		SELECT mw.window_start, mw.request_count, mw.error_count, mw.p95_ms, mw.verdict
		FROM metric_windows mw JOIN services sv USING (service_id)
		WHERE sv.name = $1 AND mw.window_start >= $2 AND mw.window_start <= $3
		ORDER BY mw.window_start`,
		e.Incident.Service, e.Incident.FirstWindow.Add(-BaselineWindows*storage.WindowSize), e.Incident.LastWindow)
	if err != nil {
		return err
	}
	defer rows.Close()
	var baseP95 []float64
	baseErrors := 0
	errs, slow := false, false
	for rows.Next() {
		var w incidents.Window
		var verdict *string
		if err := rows.Scan(&w.Start, &w.RequestCount, &w.ErrorCount, &w.P95Ms, &verdict); err != nil {
			return err
		}
		// The detector's own verdict, so the report and the incident agree.
		v, _ := c.rules.Classify(w)
		judged := v.String()
		if verdict != nil {
			judged = *verdict
		}
		id := storage.MetricEvidenceID(e.Incident.Service, w.Start)
		if w.Start.Before(e.Incident.FirstWindow) {
			// Only windows the detector would call healthy make a baseline;
			// a run-up of bad windows is part of the incident, not normal.
			if judged != incidents.Healthy.String() {
				continue
			}
			e.Baseline.Windows++
			e.Baseline.Requests += w.RequestCount
			baseErrors += w.ErrorCount
			if w.P95Ms != nil {
				baseP95 = append(baseP95, *w.P95Ms)
			}
			e.Baseline.IDs = append(e.Baseline.IDs, id)
			continue
		}
		mw := MetricWindow{ID: id, WindowStart: w.Start, RequestCount: w.RequestCount,
			ErrorRate: w.ErrorRate(), P95Ms: w.P95Ms, Unhealthy: judged == incidents.Unhealthy.String()}
		if mw.Unhealthy {
			errs = errs || mw.ErrorRate > c.rules.MaxErrorRate
			slow = slow || (w.P95Ms != nil && *w.P95Ms > c.rules.MaxP95Ms)
		}
		e.Windows = append(e.Windows, mw)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if e.Baseline.Requests > 0 {
		r := float64(baseErrors) / float64(e.Baseline.Requests)
		e.Baseline.ErrorRate = &r
	}
	if len(baseP95) > 0 {
		m := median(baseP95)
		e.Baseline.P95Ms = &m
	}
	if errs {
		e.Problem = append(e.Problem, "errors")
	}
	if slow {
		e.Problem = append(e.Problem, "latency")
	}
	return nil
}

// maxOwnDepth bounds how many of a service's own internal spans, one inside
// the other, are followed down from a request to the call it made.
const maxOwnDepth = 32

// badSpan is one failing or slow inbound request, with the call it made
// that failed or took longest.
type badSpan struct {
	ex         SpanExample
	isError    bool
	isSlow     bool
	callID     *string
	callOp     *string
	callStatus *string
	callMs     *float64
	callee     *string
	calleeSeen bool
	// broken is true when other spans of this request are missing their
	// parent, so a call it made may not be recognizable as its own.
	broken bool
}

// causes classifies the service's failing and slow requests by where they
// went wrong: in a call to a dependency, or in the service's own work.
func (c *Collector) causes(ctx context.Context, e *Evidence) error {
	rows, err := c.pool.Query(ctx, `
		SELECT b.trace_id, b.span_id, b.operation, b.start_time, b.duration_ms, b.status, b.http_status,
		       ch.span_id, ch.operation, ch.status, ch.duration_ms, ch.callee, ch.seen,
		       EXISTS (
		           SELECT 1 FROM spans o WHERE o.trace_id = b.trace_id AND o.span_id <> b.span_id
		             AND o.start_time >= b.start_time AND o.start_time <= b.end_time AND o.parent_span_id IS NOT NULL
		             AND NOT EXISTS (SELECT 1 FROM spans p WHERE p.trace_id = o.trace_id AND p.span_id = o.parent_span_id)
		       ) AS broken
		FROM (
		    SELECT sp.* FROM spans sp JOIN services sv USING (service_id)
		    WHERE sv.name = $1 AND sp.kind = 'server' AND sp.start_time >= $2 AND sp.start_time < $3
		      AND (sp.status = 'error' OR sp.duration_ms > $4)
		    ORDER BY sp.start_time LIMIT $5
		) b
		LEFT JOIN LATERAL (
		    -- The calls this request made: client spans under it, directly or
		    -- inside the service's own internal spans (own). Take the one that
		    -- failed, else the slowest.
		    WITH RECURSIVE own AS (
		        SELECT b.span_id, 0 AS depth
		        UNION ALL
		        SELECT i.span_id, own.depth + 1 FROM own
		        JOIN spans i ON i.trace_id = b.trace_id AND i.parent_span_id = own.span_id
		        WHERE i.kind = 'internal' AND i.service_id = b.service_id AND own.depth < $6
		    )
		    SELECT c.span_id, c.operation, c.status, c.duration_ms,
		           coalesce(callee.name, c.peer_service, 'an unnamed service') AS callee, callee.name IS NOT NULL AS seen
		    FROM own JOIN spans c ON c.trace_id = b.trace_id AND c.parent_span_id = own.span_id AND c.kind = 'client'
		    LEFT JOIN LATERAL (
		        SELECT sv.name FROM spans x JOIN services sv USING (service_id)
		        WHERE x.trace_id = c.trace_id AND x.parent_span_id = c.span_id AND x.kind = 'server' LIMIT 1
		    ) callee ON true
		    ORDER BY (c.status = 'error') DESC, c.duration_ms DESC LIMIT 1
		) ch ON true`,
		e.Incident.Service, e.Incident.FirstWindow, e.To, c.rules.MaxP95Ms, MaxBadSpans+1, maxOwnDepth)
	if err != nil {
		return err
	}
	defer rows.Close()
	var bad []badSpan
	for rows.Next() {
		var b badSpan
		var seen *bool
		if err := rows.Scan(&b.ex.TraceID, &b.ex.ID, &b.ex.Operation, &b.ex.StartTime, &b.ex.DurationMs,
			&b.ex.Status, &b.ex.HTTPStatus, &b.callID, &b.callOp, &b.callStatus, &b.callMs, &b.callee, &seen, &b.broken); err != nil {
			return err
		}
		b.ex.ID = storage.SpanEvidenceID(b.ex.TraceID, b.ex.ID)
		b.isError = b.ex.Status == "error"
		b.isSlow = b.ex.DurationMs > c.rules.MaxP95Ms
		b.calleeSeen = seen != nil && *seen
		bad = append(bad, b)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(bad) > MaxBadSpans {
		bad, e.Truncated = bad[:MaxBadSpans], true
	}
	e.BadSpans = len(bad)
	e.Causes = classify(bad)
	return nil
}

// classify groups bad requests into causes. A failed request is blamed on
// the call it made that also failed, if any. A slow request is blamed on
// its slowest call if that call took most of the request's time. Anything
// else is the service's own work.
func classify(bad []badSpan) []Cause {
	type key struct{ kind, where, dep, op string }
	groups := map[key]*Cause{}
	durations := map[key][]float64{}
	totals := map[string]int{}
	var order []key
	add := func(k key, b badSpan, instrumented bool, ms float64) {
		cs, ok := groups[k]
		if !ok {
			cs = &Cause{Kind: k.kind, Where: k.where, Dependency: k.dep, Operation: k.op, Instrumented: instrumented, Examples: []SpanExample{}}
			groups[k] = cs
			order = append(order, k)
		}
		cs.Count++
		if b.broken {
			cs.Broken++
		}
		totals[k.kind]++
		durations[k] = append(durations[k], ms)
		if len(cs.Examples) < MaxExampleSpans {
			x := b.ex
			if k.where == "dependency" && b.callID != nil {
				x.CallID = storage.SpanEvidenceID(b.ex.TraceID, *b.callID)
				x.CallMs = b.callMs
			}
			cs.Examples = append(cs.Examples, x)
		}
	}
	for _, b := range bad {
		hasCall := b.callID != nil && b.callee != nil
		if b.isError {
			if hasCall && *b.callStatus == "error" {
				add(key{"errors", "dependency", *b.callee, *b.callOp}, b, b.calleeSeen, *b.callMs)
			} else {
				add(key{"errors", "self", "", b.ex.Operation}, b, true, b.ex.DurationMs)
			}
		}
		if b.isSlow {
			if hasCall && *b.callMs >= slowShareOfParent*b.ex.DurationMs {
				add(key{"latency", "dependency", *b.callee, *b.callOp}, b, b.calleeSeen, *b.callMs)
			} else {
				add(key{"latency", "self", "", b.ex.Operation}, b, true, b.ex.DurationMs)
			}
		}
	}
	out := make([]Cause, 0, len(order))
	for _, k := range order {
		cs := groups[k]
		cs.Share = float64(cs.Count) / float64(totals[k.kind])
		cs.MedianCallMs = median(durations[k])
		out = append(out, *cs)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].Count > out[j].Count
	})
	return out
}

// logs groups the service's warnings and errors in the window by message.
func (c *Collector) logs(ctx context.Context, e *Evidence) error {
	rows, err := c.pool.Query(ctx, `
		SELECT upper(l.level), l.message, count(*), min(l.recorded_at), max(l.recorded_at),
		       (array_agg(l.event_id ORDER BY l.recorded_at))[1],
		       (array_agg(l.trace_id ORDER BY l.recorded_at))[1]
		FROM logs l JOIN services sv USING (service_id)
		WHERE sv.name = $1 AND l.recorded_at >= $2 AND l.recorded_at < $3
		  AND upper(l.level) IN ('WARN', 'WARNING', 'ERROR', 'FATAL')
		GROUP BY 1, 2 ORDER BY 3 DESC, 2 LIMIT $4`,
		e.Incident.Service, e.Incident.FirstWindow, e.To, MaxLogGroups)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var g LogGroup
		var eventID string
		if err := rows.Scan(&g.Level, &g.Message, &g.Count, &g.First, &g.Last, &eventID, &g.TraceID); err != nil {
			return err
		}
		g.ExampleID = storage.LogEvidenceID(eventID)
		g.Message = cutRunes(g.Message, MaxMessageRunes)
		e.Logs = append(e.Logs, g)
	}
	return rows.Err()
}

// dependencies lists what the service called, and what called it, during
// the incident.
func (c *Collector) dependencies(ctx context.Context, e *Evidence) error {
	// Outbound: the service's client spans, named by the callee's server
	// span when the callee is instrumented.
	out, err := c.edges(ctx, `
		SELECT coalesce(callee.name, c.peer_service, 'unknown'), count(*),
		       count(*) FILTER (WHERE c.status = 'error'),
		       percentile_cont(0.95) WITHIN GROUP (ORDER BY c.duration_ms),
		       bool_or(callee.name IS NOT NULL)
		FROM spans c JOIN services sv USING (service_id)
		LEFT JOIN LATERAL (
		    SELECT s2.name FROM spans x JOIN services s2 USING (service_id)
		    WHERE x.trace_id = c.trace_id AND x.parent_span_id = c.span_id AND x.kind = 'server' LIMIT 1
		) callee ON true
		WHERE sv.name = $1 AND c.kind = 'client' AND c.start_time >= $2 AND c.start_time < $3
		GROUP BY 1 ORDER BY 2 DESC LIMIT $4`, e)
	if err != nil {
		return err
	}
	e.Dependencies = out
	// Inbound: server spans of this service whose parent is another
	// service's client span.
	in, err := c.edges(ctx, `
		SELECT pv.name, count(*), count(*) FILTER (WHERE s.status = 'error'),
		       percentile_cont(0.95) WITHIN GROUP (ORDER BY s.duration_ms), true
		FROM spans s JOIN services sv USING (service_id)
		JOIN spans p ON p.trace_id = s.trace_id AND p.span_id = s.parent_span_id
		JOIN services pv ON pv.service_id = p.service_id
		WHERE sv.name = $1 AND s.kind = 'server' AND p.service_id <> s.service_id
		  AND s.start_time >= $2 AND s.start_time < $3
		GROUP BY 1 ORDER BY 2 DESC LIMIT $4`, e)
	if err != nil {
		return err
	}
	e.Callers = in
	return nil
}

func (c *Collector) edges(ctx context.Context, sql string, e *Evidence) ([]Dependency, error) {
	rows, err := c.pool.Query(ctx, sql, e.Incident.Service, e.Incident.FirstWindow, e.To, MaxDependencies)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Dependency{}
	for rows.Next() {
		var d Dependency
		if err := rows.Scan(&d.Service, &d.Calls, &d.Errors, &d.P95Ms, &d.Instrumented); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// related keeps overlapping incidents that share traces, labelled by how
// the services are connected.
func (c *Collector) related(e *Evidence, rel []incidents.Related) {
	deps, callers := map[string]bool{}, map[string]bool{}
	for _, d := range e.Dependencies {
		deps[d.Service] = true
	}
	for _, d := range e.Callers {
		callers[d.Service] = true
	}
	for _, r := range rel {
		if len(e.Related) == MaxRelated {
			break
		}
		relation := "shared"
		switch {
		case deps[r.Service]:
			relation = "dependency"
		case callers[r.Service]:
			relation = "caller"
		}
		e.Related = append(e.Related, RelatedIncident{
			ID: IncidentEvidenceID(r.IncidentID), IncidentID: r.IncidentID, Service: r.Service,
			Status: r.Status, SharedTraces: r.SharedTraces, Relation: relation,
		})
	}
}

// gaps names what this bundle cannot show, so reports can say so.
func gaps(e *Evidence) []string {
	g := []string{
		"IncidentLens collects requests, traces, logs and errors only. CPU, memory, connection pools, queue depth and configuration changes are not collected.",
	}
	if e.Version == "" {
		g = append(g, e.Incident.Service+" does not say which version it runs (service.version), so a release just before the incident cannot be seen or ruled out.")
	}
	if e.Silence != nil {
		g = append(g, "Silence looks the same whether a service crashed, was stopped on purpose, or only lost its connection to IncidentLens.")
		if e.Silence.CallsSince == 0 {
			g = append(g, "No calls to "+e.Incident.Service+" were seen after it went quiet, so nothing here shows whether it still answers.")
		}
	} else if e.Baseline.Windows < 3 {
		g = append(g, "Fewer than 3 healthy windows before the incident, so there is little normal behaviour to compare with.")
	}
	if e.Silence != nil {
		// Nothing below applies: there are no requests to classify.
	} else if e.BadSpans == 0 {
		g = append(g, "No failing or slow requests were found in the window, so the cause cannot be located from traces.")
	} else if e.BadSpans < 20 {
		g = append(g, "Fewer than 20 failing or slow requests, so the breakdown by cause rests on a small sample.")
	}
	if e.Truncated {
		g = append(g, "More failing or slow requests than the examination limit; only the first "+itoa(MaxBadSpans)+" were classified.")
	}
	for _, cs := range e.Causes {
		if cs.Where == "self" && cs.Broken > 0 {
			g = append(g, itoa(int64(cs.Broken))+" of "+itoa(int64(cs.Count))+" of the requests blamed on "+e.Incident.Service+
				" itself have spans missing from their trace, so a failing call may be hidden.")
		}
		if cs.Where == "dependency" && !cs.Instrumented {
			g = append(g, cs.Dependency+" sends no telemetry of its own, so what happened inside it cannot be seen; only the calls to it were measured.")
		}
	}
	if len(e.Logs) == 0 {
		g = append(g, "No warning or error logs from "+e.Incident.Service+" in the window.")
	}
	if e.Incident.Status != "resolved" {
		g = append(g, "The incident is still "+e.Incident.Status+", so telemetry is still arriving and these numbers can change.")
	}
	return dedupe(g)
}

func dedupe(in []string) []string {
	seen := map[string]bool{}
	out := in[:0]
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func median(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	s := append([]float64(nil), xs...)
	sort.Float64s(s)
	n := len(s)
	if n%2 == 1 {
		return s[n/2]
	}
	return (s[n/2-1] + s[n/2]) / 2
}
