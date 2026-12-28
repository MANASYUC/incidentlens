package incidents

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/MANASYUC/incidentlens/internal/storage"
)

// ErrNotFound is returned when an incident does not exist.
var ErrNotFound = errors.New("incident not found")

// Store reads incidents for the API.
type Store struct{ pool *pgxpool.Pool }

// NewStore returns a Store.
func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

// Incident is one row of GET /v1/incidents.
type Incident struct {
	IncidentID  int64  `json:"incident_id"`
	Fingerprint string `json:"fingerprint"`
	// Kind is "health" (errors or latency) or "silence" (stopped reporting).
	Kind          string     `json:"kind"`
	Service       string     `json:"service"`
	Status        string     `json:"status"`
	Title         string     `json:"title"`
	OpenedAt      time.Time  `json:"opened_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
	ResolvedAt    *time.Time `json:"resolved_at"`
	FirstWindow   time.Time  `json:"first_window"`
	LastWindow    time.Time  `json:"last_window"`
	PeakErrorRate float64    `json:"peak_error_rate"`
	PeakP95Ms     *float64   `json:"peak_p95_ms"`
}

// Event is one entry in an incident's timeline.
type Event struct {
	RecordedAt   time.Time  `json:"recorded_at"`
	Kind         string     `json:"kind"`
	Message      string     `json:"message"`
	WindowStart  *time.Time `json:"window_start"`
	RequestCount *int       `json:"request_count"`
	ErrorRate    *float64   `json:"error_rate"`
	P95Ms        *float64   `json:"p95_ms"`
	// EvidenceID names the metric window this event was judged on.
	EvidenceID string `json:"evidence_id,omitempty"`
}

// Related is another incident that overlapped in time and shared traces.
type Related struct {
	Incident
	SharedTraces  int    `json:"shared_traces"`
	SampleTraceID string `json:"sample_trace_id"`
}

// SampleTrace is an example request from the incident's window.
type SampleTrace struct {
	TraceID    string    `json:"trace_id"`
	Operation  string    `json:"operation"`
	StartTime  time.Time `json:"start_time"`
	DurationMs float64   `json:"duration_ms"`
	Status     string    `json:"status"`
	HTTPStatus *int      `json:"http_status"`
}

// Detail is GET /v1/incidents/{id}.
type Detail struct {
	Incident
	Events       []Event       `json:"events"`
	Related      []Related     `json:"related"`
	SampleTraces []SampleTrace `json:"sample_traces"`
}

const incidentCols = `i.incident_id, i.fingerprint, i.kind, s.name, i.status, i.title, i.opened_at, i.updated_at,
	i.resolved_at, i.first_window, i.last_window, i.peak_error_rate, i.peak_p95_ms`

func scanIncident(row pgx.Row, extra ...any) (Incident, error) {
	var i Incident
	dest := append([]any{&i.IncidentID, &i.Fingerprint, &i.Kind, &i.Service, &i.Status, &i.Title, &i.OpenedAt,
		&i.UpdatedAt, &i.ResolvedAt, &i.FirstWindow, &i.LastWindow, &i.PeakErrorRate, &i.PeakP95Ms}, extra...)
	return i, row.Scan(dest...)
}

// List returns incidents, newest first. status may be "", "active"
// (open or recovering), or one exact status.
func (s *Store) List(ctx context.Context, status string, limit int) ([]Incident, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+incidentCols+` FROM incidents i JOIN services s USING (service_id)
		WHERE $1 = '' OR ($1 = 'active' AND i.status <> 'resolved') OR i.status = $1
		ORDER BY i.opened_at DESC, i.incident_id DESC LIMIT $2`, status, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Incident{}
	for rows.Next() {
		i, err := scanIncident(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, i)
	}
	return out, rows.Err()
}

// CountActive says how many incidents are open and how many are recovering.
func (s *Store) CountActive(ctx context.Context) (open, recovering int, err error) {
	err = s.pool.QueryRow(ctx, `
		SELECT count(*) FILTER (WHERE status = 'open'), count(*) FILTER (WHERE status = 'recovering')
		FROM incidents WHERE status <> 'resolved'`).Scan(&open, &recovering)
	return open, recovering, err
}

// Get returns one incident with its timeline, related incidents and sample traces.
func (s *Store) Get(ctx context.Context, id int64) (*Detail, error) {
	inc, err := scanIncident(s.pool.QueryRow(ctx, `
		SELECT `+incidentCols+` FROM incidents i JOIN services s USING (service_id)
		WHERE i.incident_id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	d := &Detail{Incident: inc, Events: []Event{}, Related: []Related{}, SampleTraces: []SampleTrace{}}

	rows, err := s.pool.Query(ctx, `
		SELECT recorded_at, kind, message, window_start, request_count, error_rate, p95_ms
		FROM incident_events WHERE incident_id = $1 ORDER BY recorded_at, event_id`, id)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var e Event
		if err := rows.Scan(&e.RecordedAt, &e.Kind, &e.Message, &e.WindowStart, &e.RequestCount, &e.ErrorRate, &e.P95Ms); err != nil {
			rows.Close()
			return nil, err
		}
		if e.WindowStart != nil {
			e.EvidenceID = storage.MetricEvidenceID(inc.Service, *e.WindowStart)
		}
		d.Events = append(d.Events, e)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// The incident's unhealthy span of time, padded by a window each side.
	from := inc.FirstWindow.Add(-storage.WindowSize)
	to := inc.LastWindow.Add(2 * storage.WindowSize)

	// Related: incidents on other services, overlapping in time, whose
	// service appears in the same traces as this one. Shared traces are
	// evidence of a dependency, which time overlap alone is not.
	rows, err = s.pool.Query(ctx, `
		WITH mine AS (
		    SELECT DISTINCT sp.trace_id FROM spans sp JOIN incidents i ON i.service_id = sp.service_id
		    WHERE i.incident_id = $1 AND sp.start_time >= $2 AND sp.start_time < $3
		)
		SELECT `+incidentCols+`, shared.n, shared.sample
		FROM incidents i JOIN services s USING (service_id)
		CROSS JOIN LATERAL (
		    SELECT count(DISTINCT o.trace_id) AS n, min(o.trace_id) AS sample
		    FROM spans o JOIN mine USING (trace_id)
		    WHERE o.service_id = i.service_id AND o.start_time >= $2 AND o.start_time < $3
		) shared
		WHERE i.incident_id <> $1 AND i.service_id <> (SELECT service_id FROM incidents WHERE incident_id = $1)
		  AND i.first_window < $3 AND i.last_window + interval '30 seconds' > $2
		  AND shared.n > 0
		ORDER BY shared.n DESC LIMIT 10`, id, from, to)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var r Related
		i, err := scanIncident(rows, &r.SharedTraces, &r.SampleTraceID)
		if err != nil {
			rows.Close()
			return nil, err
		}
		r.Incident = i
		d.Related = append(d.Related, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Sample traces: this service's worst inbound requests in the window,
	// errors first, then slowest.
	rows, err = s.pool.Query(ctx, `
		SELECT sp.trace_id, sp.operation, sp.start_time, sp.duration_ms, sp.status, sp.http_status
		FROM spans sp JOIN incidents i ON i.service_id = sp.service_id
		WHERE i.incident_id = $1 AND sp.kind = 'server' AND sp.start_time >= $2 AND sp.start_time < $3
		ORDER BY (sp.status = 'error') DESC, sp.duration_ms DESC LIMIT 5`, id, inc.FirstWindow, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var t SampleTrace
		if err := rows.Scan(&t.TraceID, &t.Operation, &t.StartTime, &t.DurationMs, &t.Status, &t.HTTPStatus); err != nil {
			return nil, err
		}
		d.SampleTraces = append(d.SampleTraces, t)
	}
	return d, rows.Err()
}

// ErrNotActive is returned when closing an incident that has already ended.
var ErrNotActive = errors.New("incident is not active")

// Close ends an active incident by hand: for a service that was retired or
// renamed, or a problem known to be over. If the service is in fact still
// failing, the detector opens a new incident on its next bad windows.
func (s *Store) Close(ctx context.Context, id int64) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE incidents SET status = 'resolved', resolved_at = now(), updated_at = now()
			WHERE incident_id = $1 AND status <> 'resolved'`, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			var exists bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM incidents WHERE incident_id = $1)`, id).Scan(&exists); err != nil {
				return err
			}
			if !exists {
				return ErrNotFound
			}
			return ErrNotActive
		}
		_, err = tx.Exec(ctx, `INSERT INTO incident_events (incident_id, recorded_at, kind, message) VALUES ($1, now(), 'closed', 'closed by hand')`, id)
		return err
	})
}
