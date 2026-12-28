package storage

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/MANASYUC/incidentlens/internal/telemetry"
)

// ServiceSummary is one row of GET /v1/services.
type ServiceSummary struct {
	Name string `json:"name"`
	// Environment is where the service runs, or "" for production.
	Environment  string     `json:"environment"`
	FirstSeenAt  time.Time  `json:"first_seen_at"`
	LastSpanAt   *time.Time `json:"last_span_at"`
	Requests     int        `json:"requests"`
	Errors       int        `json:"errors"`
	ErrorRate    *float64   `json:"error_rate"`
	RPS          float64    `json:"rps"`
	P95Ms        *float64   `json:"p95_ms"`
	Instrumented bool       `json:"instrumented"`
	// MaxP95Ms is the detector's latency limit for this service. The API
	// fills it in.
	MaxP95Ms float64 `json:"max_p95_ms"`
	// Health is the detector's verdict: healthy, degraded, low_traffic,
	// no_data, or unknown before the detector has judged the service.
	Health       string  `json:"health"`
	HealthReason *string `json:"health_reason"`
	// Version is the newest version seen, and VersionSince when it began to
	// run. Null for a service that does not say.
	Version      *string    `json:"version"`
	VersionSince *time.Time `json:"version_since"`
	// ActiveIncidentID is the service's open or recovering incident, if any.
	ActiveIncidentID *int64 `json:"active_incident_id"`
}

// Services summarizes each service's inbound requests over [from, to).
// p95 is computed from raw span durations in the range, never by
// averaging per-window percentiles.
//
// A service is listed while any of its spans are stored, while it is called
// in the range (a dependency that sends no telemetry), or while it has an
// active incident. So one that was renamed or retired leaves the list when
// its telemetry expires.
func (s *Store) Services(ctx context.Context, from, to time.Time) ([]ServiceSummary, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT sv.name, sv.first_seen_at,
		       (SELECT max(start_time) FROM spans x WHERE x.service_id = sv.service_id) AS last_span,
		       count(sp.*) AS requests,
		       count(sp.*) FILTER (WHERE sp.status = 'error') AS errors,
		       percentile_cont(0.95) WITHIN GROUP (ORDER BY sp.duration_ms) AS p95,
		       EXISTS (SELECT 1 FROM spans x WHERE x.service_id = sv.service_id) AS instrumented,
		       coalesce((SELECT h.state FROM service_health h WHERE h.service_id = sv.service_id), 'unknown'),
		       (SELECT h.reason FROM service_health h WHERE h.service_id = sv.service_id),
		       (SELECT i.incident_id FROM incidents i WHERE i.service_id = sv.service_id AND i.status <> 'resolved'
		        ORDER BY i.opened_at DESC LIMIT 1),
		       ver.version, ver.since
		FROM services sv
		LEFT JOIN LATERAL (
		    -- While a release rolls out two versions run, and the newer one is
		    -- shown. One that is no longer seen was taken back.
		    SELECT version, since FROM service_versions WHERE service_id = sv.service_id
		    ORDER BY last_seen > max(last_seen) OVER () - interval '2 minutes' DESC, since DESC, version LIMIT 1
		) ver ON true
		LEFT JOIN spans sp ON sp.service_id = sv.service_id AND sp.kind = 'server'
		                  AND sp.start_time >= $1 AND sp.start_time < $2
		WHERE EXISTS (SELECT 1 FROM spans x WHERE x.service_id = sv.service_id)
		   OR sv.name IN (SELECT x.peer_service FROM spans x WHERE x.kind = 'client' AND x.peer_service IS NOT NULL
		                  AND x.start_time >= $1 AND x.start_time < $2)
		   OR EXISTS (SELECT 1 FROM incidents i WHERE i.service_id = sv.service_id AND i.status <> 'resolved')
		GROUP BY sv.service_id, ver.version, ver.since
		ORDER BY sv.name`, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	secs := to.Sub(from).Seconds()
	out := []ServiceSummary{}
	for rows.Next() {
		var r ServiceSummary
		if err := rows.Scan(&r.Name, &r.FirstSeenAt, &r.LastSpanAt, &r.Requests, &r.Errors, &r.P95Ms, &r.Instrumented, &r.Health, &r.HealthReason, &r.ActiveIncidentID,
			&r.Version, &r.VersionSince); err != nil {
			return nil, err
		}
		_, r.Environment = telemetry.SplitServiceKey(r.Name)
		if r.Requests > 0 {
			er := float64(r.Errors) / float64(r.Requests)
			r.ErrorRate = &er
		}
		// Divide by the time the service was actually observed in the
		// range, so a service seen for 1 minute of a 15-minute range is not
		// reported at a fifteenth of its real rate.
		observed := secs
		if since := to.Sub(r.FirstSeenAt).Seconds(); since > 0 && since < observed {
			observed = max(since, WindowSize.Seconds())
		}
		if observed > 0 {
			r.RPS = float64(r.Requests) / observed
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Edge is one observed caller → callee relationship.
type Edge struct {
	From   string   `json:"from"`
	To     string   `json:"to"`
	Calls  int      `json:"calls"`
	Errors int      `json:"errors"`
	P95Ms  *float64 `json:"p95_ms"`
	// SampleTraceID is one trace that proves this edge exists: the most
	// recent failing call when Errors > 0, otherwise the most recent call.
	SampleTraceID string `json:"sample_trace_id"`
}

// Graph returns caller → callee edges from client spans in [from, to).
//
// The callee is named, in order of trust, by the server span the call
// produced (its child in the same trace: that service reported itself),
// then by the client's own peer attribute. So a call to an instrumented
// service is drawn to that service even when the caller only knew an IP
// address, and an uninstrumented dependency (a database) still appears
// under its peer name.
func (s *Store) Graph(ctx context.Context, from, to time.Time) ([]Edge, error) {
	rows, err := s.pool.Query(ctx, `
		WITH calls AS (
		    SELECT sv.name AS caller, coalesce(csv.name, sp.peer_service) AS callee,
		           sp.status, sp.duration_ms, sp.trace_id, sp.start_time
		    FROM spans sp
		    JOIN services sv USING (service_id)
		    -- The span that answered the call. One pass over the server spans
		    -- is several times faster than looking each one up. The five
		    -- minutes allow for clocks that differ between machines.
		    LEFT JOIN (
		        SELECT DISTINCT trace_id, parent_span_id, service_id FROM spans
		        WHERE kind = 'server' AND start_time >= $1::timestamptz - interval '5 minutes'
		    ) ch ON ch.trace_id = sp.trace_id AND ch.parent_span_id = sp.span_id AND ch.service_id <> sp.service_id
		    LEFT JOIN services csv ON csv.service_id = ch.service_id
		    WHERE sp.kind = 'client' AND sp.start_time >= $1 AND sp.start_time < $2
		)
		SELECT caller, callee, count(*),
		       count(*) FILTER (WHERE status = 'error'),
		       percentile_cont(0.95) WITHIN GROUP (ORDER BY duration_ms),
		       -- The sample should show what the edge's colour claims: the most
		       -- recent failing call if there was one, else the most recent call.
		       (array_agg(trace_id ORDER BY status = 'error' DESC, start_time DESC))[1]
		FROM calls WHERE callee IS NOT NULL
		GROUP BY caller, callee
		ORDER BY caller, callee`, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Edge{}
	for rows.Next() {
		var e Edge
		if err := rows.Scan(&e.From, &e.To, &e.Calls, &e.Errors, &e.P95Ms, &e.SampleTraceID); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// MetricWindow is one 30-second aggregate.
type MetricWindow struct {
	ID           string    `json:"id"`
	Service      string    `json:"service"`
	WindowStart  time.Time `json:"window_start"`
	RequestCount int       `json:"request_count"`
	ErrorCount   int       `json:"error_count"`
	ErrorRate    float64   `json:"error_rate"`
	RPS          float64   `json:"rps"`
	P50Ms        *float64  `json:"p50_ms"`
	P95Ms        *float64  `json:"p95_ms"`
	// Verdict is the detector's: healthy, unhealthy or insufficient, with its
	// reason. Null while the window is not judged yet.
	Verdict       *string `json:"verdict"`
	VerdictReason *string `json:"verdict_reason"`
}

// Metrics returns windows in [from, to), optionally for one service.
func (s *Store) Metrics(ctx context.Context, service string, from, to time.Time) ([]MetricWindow, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT sv.name, mw.window_start, mw.request_count, mw.error_count, mw.p50_ms, mw.p95_ms, mw.verdict, mw.verdict_reason
		FROM metric_windows mw JOIN services sv USING (service_id)
		WHERE mw.window_start >= $1 AND mw.window_start < $2
		  AND ($3 = '' OR sv.name = $3)
		ORDER BY sv.name, mw.window_start`, from, to, service)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MetricWindow{}
	for rows.Next() {
		var m MetricWindow
		if err := rows.Scan(&m.Service, &m.WindowStart, &m.RequestCount, &m.ErrorCount, &m.P50Ms, &m.P95Ms, &m.Verdict, &m.VerdictReason); err != nil {
			return nil, err
		}
		m.ID = MetricEvidenceID(m.Service, m.WindowStart)
		if m.RequestCount > 0 {
			m.ErrorRate = float64(m.ErrorCount) / float64(m.RequestCount)
		}
		m.RPS = float64(m.RequestCount) / WindowSize.Seconds()
		out = append(out, m)
	}
	return out, rows.Err()
}

// MetricEvidenceID is a stable ID for a metric window, used in AI evidence.
func MetricEvidenceID(service string, start time.Time) string {
	return "metric:" + service + "@" + start.UTC().Format(time.RFC3339)
}

// Cursor marks the last row of a page. ID breaks ties, because many rows can
// share one timestamp and a time-only cursor would skip the rest of them.
type Cursor struct {
	Time time.Time
	ID   string
}

// args returns the cursor as two nullable SQL parameters.
func (c *Cursor) args() (*time.Time, *string) {
	if c == nil {
		return nil, nil
	}
	return &c.Time, &c.ID
}

// TraceSummary is one row of GET /v1/traces.
type TraceSummary struct {
	TraceID     string    `json:"trace_id"`
	RootService string    `json:"root_service"`
	RootOp      string    `json:"root_operation"`
	StartTime   time.Time `json:"start_time"`
	DurationMs  float64   `json:"duration_ms"`
	SpanCount   int       `json:"span_count"`
	Services    []string  `json:"services"`
	HasError    bool      `json:"has_error"`
	// Complete is false when a span references a parent that never arrived.
	Complete bool `json:"complete"`
}

// TraceFilter narrows GET /v1/traces.
type TraceFilter struct {
	From, To      time.Time
	Service       string
	ErrorsOnly    bool
	MinDurationMs float64
	Before        *Cursor // keyset cursor: traces after this one in the list
	Limit         int
}

// firstSlice is how far back Traces looks first; each further look is four
// times longer.
const firstSlice = 5 * time.Second

// Traces lists traces newest first, using keyset pagination on
// (start time, trace ID).
//
// A trace's start, duration and status come from all of its spans, so the
// database cannot read "the newest 50 traces" off an index. Grouping every
// trace in the range to show 50 of them took seconds on a busy system.
// Instead this walks backwards through slices of time and stops as soon as
// the page is full. A trace belongs to exactly one slice, the one its first
// span is in, so the pages are the same as grouping everything. The service
// and error filters match on spans inside the range.
func (s *Store) Traces(ctx context.Context, f TraceFilter) ([]TraceSummary, error) {
	out := []TraceSummary{}
	hi := f.To
	if f.Before != nil && f.Before.Time.Before(hi) {
		hi = f.Before.Time.Add(time.Microsecond) // the cursor's own time still counts: ties
		if !f.From.Before(hi) {
			hi = f.From.Add(time.Microsecond) // paging through traces that began before the range
		}
	}
	for slice := firstSlice; len(out) < f.Limit && f.From.Before(hi); slice *= 4 {
		lo := hi.Add(-slice)
		if lo.Before(f.From) {
			lo = f.From
		}
		page, err := s.traceSlice(ctx, f, lo, hi, f.Limit-len(out))
		if err != nil {
			return nil, err
		}
		out = append(out, page...)
		hi = lo
	}
	return out, nil
}

// traceSlice returns up to limit traces whose first span is in [lo, hi). The
// last slice (lo = f.From) also has traces that began before the range and
// continue into it.
func (s *Store) traceSlice(ctx context.Context, f TraceFilter, lo, hi time.Time, limit int) ([]TraceSummary, error) {
	// A filter picks the candidates by its own index. A matching span can be
	// later than the trace's first span, so filtered candidates come from
	// everything after lo, not just this slice.
	last := lo.Equal(f.From)
	candidates, until := `true`, hi
	if last {
		until = f.To
	}
	switch {
	case f.ErrorsOnly:
		candidates, until = `c.status = 'error'`, f.To
	case f.Service != "":
		candidates, until = `c.service_id = (SELECT service_id FROM services WHERE name = $3)`, f.To
	}
	beforeTime, beforeID := f.Before.args()
	rows, err := s.pool.Query(ctx, `
		WITH page AS (
		    SELECT sp.trace_id, min(sp.start_time) AS started
		    FROM (SELECT DISTINCT c.trace_id FROM spans c
		          WHERE c.start_time >= $1 AND c.start_time < $2 AND `+candidates+`) t
		    JOIN spans sp USING (trace_id) JOIN services sv USING (service_id)
		    GROUP BY sp.trace_id
		    HAVING min(sp.start_time) < $4 AND ($5 OR min(sp.start_time) >= $1)
		       AND ($3 = '' OR bool_or(sv.name = $3 AND sp.start_time >= $11 AND sp.start_time < $12))
		       AND (NOT $6 OR bool_or(sp.status = 'error' AND sp.start_time >= $11 AND sp.start_time < $12))
		       AND EXTRACT(EPOCH FROM max(sp.end_time) - min(sp.start_time)) * 1000 >= $7
		       AND ($8::timestamptz IS NULL OR (min(sp.start_time), sp.trace_id) < ($8, $9::text))
		    ORDER BY started DESC, sp.trace_id DESC
		    LIMIT $10
		)
		SELECT sp.trace_id,
		       (array_agg(sv.name ORDER BY sp.parent_span_id NULLS FIRST, sp.start_time))[1],
		       (array_agg(sp.operation ORDER BY sp.parent_span_id NULLS FIRST, sp.start_time))[1],
		       min(sp.start_time),
		       EXTRACT(EPOCH FROM max(sp.end_time) - min(sp.start_time)) * 1000,
		       count(*),
		       array_agg(DISTINCT sv.name),
		       bool_or(sp.status = 'error'),
		       bool_and(sp.parent_span_id IS NULL OR EXISTS (
		           SELECT 1 FROM spans p WHERE p.trace_id = sp.trace_id AND p.span_id = sp.parent_span_id))
		FROM page JOIN spans sp USING (trace_id) JOIN services sv USING (service_id)
		GROUP BY sp.trace_id
		ORDER BY min(sp.start_time) DESC, sp.trace_id DESC`,
		lo, until, f.Service, hi, last, f.ErrorsOnly, f.MinDurationMs, beforeTime, beforeID, limit, f.From, f.To)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TraceSummary{}
	for rows.Next() {
		var t TraceSummary
		if err := rows.Scan(&t.TraceID, &t.RootService, &t.RootOp, &t.StartTime, &t.DurationMs,
			&t.SpanCount, &t.Services, &t.HasError, &t.Complete); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// SpanRow is a stored span.
type SpanRow struct {
	ID           string            `json:"id"`
	TraceID      string            `json:"trace_id"`
	SpanID       string            `json:"span_id"`
	ParentSpanID *string           `json:"parent_span_id"`
	Service      string            `json:"service"`
	Operation    string            `json:"operation"`
	Kind         string            `json:"kind"`
	StartTime    time.Time         `json:"start_time"`
	EndTime      time.Time         `json:"end_time"`
	DurationMs   float64           `json:"duration_ms"`
	Status       string            `json:"status"`
	HTTPStatus   *int              `json:"http_status"`
	PeerService  *string           `json:"peer_service"`
	Attributes   map[string]string `json:"attributes,omitempty"`
	Version      *string           `json:"version"`
	// StatusMessage is the author's own words for why the span failed.
	StatusMessage *string `json:"status_message"`
}

// SpanEvidenceID is a stable ID for a span, used in AI evidence.
func SpanEvidenceID(traceID, spanID string) string { return "span:" + traceID + ":" + spanID }

// LogRow is a stored log event.
type LogRow struct {
	ID         string            `json:"id"`
	EventID    string            `json:"event_id"`
	RecordedAt time.Time         `json:"recorded_at"`
	Service    string            `json:"service"`
	Level      string            `json:"level"`
	Message    string            `json:"message"`
	TraceID    *string           `json:"trace_id"`
	SpanID     *string           `json:"span_id"`
	Attributes map[string]string `json:"attributes,omitempty"`
	// Exception is the error this log reported, or null.
	Exception *ExceptionInfo `json:"exception"`
}

// ExceptionInfo is what the code said about an error.
type ExceptionInfo struct {
	Type       string `json:"type"`
	Message    string `json:"message"`
	Stacktrace string `json:"stacktrace"`
}

// ExceptionRow is one error recorded in a trace.
type ExceptionRow struct {
	// ID is the evidence ID of the span or log that carried it.
	ID         string    `json:"id"`
	RecordedAt time.Time `json:"recorded_at"`
	Service    string    `json:"service"`
	SpanID     *string   `json:"span_id"`
	ExceptionInfo
}

// LogEvidenceID is a stable ID for a log, used in AI evidence.
func LogEvidenceID(eventID string) string { return "log:" + eventID }

// Trace is a full trace with its correlated logs.
type Trace struct {
	TraceID string    `json:"trace_id"`
	Spans   []SpanRow `json:"spans"`
	Logs    []LogRow  `json:"logs"`
	// Exceptions are the errors recorded by the trace's spans and logs.
	Exceptions []ExceptionRow `json:"exceptions"`
	// MissingParents lists parent span IDs referenced but never received.
	MissingParents []string `json:"missing_parents"`
}

const spanCols = `sp.trace_id, sp.span_id, sp.parent_span_id, sv.name, sp.operation, sp.kind,
	sp.start_time, sp.end_time, sp.duration_ms, sp.status, sp.http_status, sp.peer_service, sp.attributes,
	sp.version, sp.status_message`

func scanSpan(row interface{ Scan(...any) error }) (SpanRow, error) {
	var r SpanRow
	var attrs []byte
	err := row.Scan(&r.TraceID, &r.SpanID, &r.ParentSpanID, &r.Service, &r.Operation, &r.Kind,
		&r.StartTime, &r.EndTime, &r.DurationMs, &r.Status, &r.HTTPStatus, &r.PeerService, &attrs,
		&r.Version, &r.StatusMessage)
	if err == nil && len(attrs) > 0 {
		_ = json.Unmarshal(attrs, &r.Attributes)
	}
	r.ID = SpanEvidenceID(r.TraceID, r.SpanID)
	return r, err
}

const logCols = `l.event_id, l.recorded_at, sv.name, l.level, l.message, l.trace_id, l.span_id, l.attributes,
	x.type, x.message, x.stacktrace`

// logExceptions joins the error that a log reported, if any.
const logExceptions = ` LEFT JOIN exceptions x ON x.source_id = 'log:' || l.event_id AND x.seq = 0 `

func scanLog(row interface{ Scan(...any) error }) (LogRow, error) {
	var r LogRow
	var attrs []byte
	var typ, msg, stack *string
	err := row.Scan(&r.EventID, &r.RecordedAt, &r.Service, &r.Level, &r.Message, &r.TraceID, &r.SpanID, &attrs, &typ, &msg, &stack)
	if typ != nil && msg != nil && stack != nil {
		r.Exception = &ExceptionInfo{Type: *typ, Message: *msg, Stacktrace: *stack}
	}
	if err == nil && len(attrs) > 0 {
		_ = json.Unmarshal(attrs, &r.Attributes)
	}
	r.ID = LogEvidenceID(r.EventID)
	return r, err
}

// TraceByID returns the spans and logs of one trace, or nil if unknown.
func (s *Store) TraceByID(ctx context.Context, traceID string) (*Trace, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+spanCols+`
		FROM spans sp JOIN services sv USING (service_id)
		WHERE sp.trace_id = $1 ORDER BY sp.start_time LIMIT 1000`, traceID)
	if err != nil {
		return nil, err
	}
	t := &Trace{TraceID: traceID, Spans: []SpanRow{}, Logs: []LogRow{}, Exceptions: []ExceptionRow{}, MissingParents: []string{}}
	have := map[string]bool{}
	for rows.Next() {
		r, err := scanSpan(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		have[r.SpanID] = true
		t.Spans = append(t.Spans, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(t.Spans) == 0 {
		return nil, nil
	}
	for _, sp := range t.Spans {
		if sp.ParentSpanID != nil && !have[*sp.ParentSpanID] {
			t.MissingParents = append(t.MissingParents, *sp.ParentSpanID)
		}
	}
	if t.Exceptions, err = s.traceExceptions(ctx, traceID); err != nil {
		return nil, err
	}
	t.Logs, err = s.Logs(ctx, LogFilter{TraceID: traceID, From: time.Unix(0, 0), To: time.Now().Add(time.Hour), Limit: 500, Ascending: true})
	return t, err
}

func (s *Store) traceExceptions(ctx context.Context, traceID string) ([]ExceptionRow, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT x.source_id, x.recorded_at, sv.name, x.span_id, x.type, x.message, x.stacktrace
		FROM exceptions x JOIN services sv USING (service_id)
		WHERE x.trace_id = $1 ORDER BY x.recorded_at, x.source_id, x.seq LIMIT 200`, traceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ExceptionRow{}
	for rows.Next() {
		var x ExceptionRow
		if err := rows.Scan(&x.ID, &x.RecordedAt, &x.Service, &x.SpanID, &x.Type, &x.Message, &x.Stacktrace); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// Version is one stretch of time in which a version of a service was running.
type Version struct {
	Version  string    `json:"version"`
	Since    time.Time `json:"since"`
	LastSeen time.Time `json:"last_seen"`
}

// Versions lists the versions of a service, the one released last first.
func (s *Store) Versions(ctx context.Context, service string) ([]Version, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT v.version, v.since, v.last_seen FROM service_versions v JOIN services sv USING (service_id)
		WHERE sv.name = $1 ORDER BY v.since DESC, v.version LIMIT 20`, service)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Version])
}

// LogFilter narrows GET /v1/logs.
type LogFilter struct {
	From, To  time.Time
	Service   string
	Level     string // minimum level: debug < info < warn < error
	TraceID   string
	Query     string  // case-insensitive substring of message
	Before    *Cursor // keyset cursor; only valid newest first
	Limit     int
	Ascending bool
}

// Logs lists logs newest first (or oldest first if Ascending).
func (s *Store) Logs(ctx context.Context, f LogFilter) ([]LogRow, error) {
	order := "DESC"
	if f.Ascending {
		order = "ASC"
	}
	beforeTime, beforeID := f.Before.args()
	rows, err := s.pool.Query(ctx, `SELECT `+logCols+`
		FROM logs l JOIN services sv USING (service_id)`+logExceptions+`
		WHERE l.recorded_at >= $1 AND l.recorded_at < $2
		  AND ($3 = '' OR sv.name = $3)
		  AND ($4 = '' OR array_position(ARRAY['debug','info','warn','error'], l.level)
		                  >= array_position(ARRAY['debug','info','warn','error'], $4))
		  AND ($5 = '' OR l.trace_id = $5)
		  AND ($6 = '' OR l.message ILIKE '%' || $6 || '%')
		  AND ($7::timestamptz IS NULL OR (l.recorded_at, l.event_id) < ($7, $8::text))
		ORDER BY l.recorded_at `+order+`, l.event_id `+order+`
		LIMIT $9`, f.From, f.To, f.Service, f.Level, f.TraceID, escapeLike(f.Query), beforeTime, beforeID, f.Limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []LogRow{}
	for rows.Next() {
		r, err := scanLog(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func escapeLike(s string) string {
	r := make([]rune, 0, len(s))
	for _, c := range s {
		if c == '%' || c == '_' || c == '\\' {
			r = append(r, '\\')
		}
		r = append(r, c)
	}
	return string(r)
}

// SpansFilter narrows span searches used by evidence retrieval.
type SpansFilter struct {
	From, To   time.Time
	Service    string
	Kind       string
	ErrorsOnly bool
	OrderBy    string // "duration" or "time"
	Limit      int
}

// Spans returns spans matching f.
func (s *Store) Spans(ctx context.Context, f SpansFilter) ([]SpanRow, error) {
	order := "sp.start_time DESC"
	if f.OrderBy == "duration" {
		order = "sp.duration_ms DESC"
	}
	rows, err := s.pool.Query(ctx, `SELECT `+spanCols+`
		FROM spans sp JOIN services sv USING (service_id)
		WHERE sp.start_time >= $1 AND sp.start_time < $2
		  AND ($3 = '' OR sv.name = $3)
		  AND ($4 = '' OR sp.kind = $4)
		  AND (NOT $5 OR sp.status = 'error')
		ORDER BY `+order+` LIMIT $6`, f.From, f.To, f.Service, f.Kind, f.ErrorsOnly, f.Limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SpanRow{}
	for rows.Next() {
		r, err := scanSpan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
