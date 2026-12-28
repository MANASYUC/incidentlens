// Package storage reads and writes IncidentLens telemetry in PostgreSQL.
package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/MANASYUC/incidentlens/internal/telemetry"
)

// WindowSize is the fixed metric window. Changing it means recomputing history.
const WindowSize = 30 * time.Second

// Store wraps the telemetry database.
type Store struct {
	pool *pgxpool.Pool
}

// New returns a Store.
func New(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

// Pool exposes the pool for transactions owned by callers (the worker).
func (s *Store) Pool() *pgxpool.Pool { return s.pool }

// WriteResult reports what a batch write changed.
type WriteResult struct {
	SpansInserted int64
	LogsInserted  int64
}

// WriteBatch persists a batch inside tx. Inserts use ON CONFLICT DO NOTHING
// on the natural keys (trace_id+span_id, event_id), so writing the same
// batch twice stores each item once. Every metric window that received a
// server span is marked stale in the same transaction, for RecomputeMetrics.
func WriteBatch(ctx context.Context, tx pgx.Tx, b *telemetry.Batch) (WriteResult, error) {
	var res WriteResult
	ids, err := upsertServices(ctx, tx, b)
	if err != nil {
		return res, fmt.Errorf("services: %w", err)
	}

	stored := map[string]bool{} // evidence IDs of what this batch added
	if n := len(b.Spans); n > 0 {
		var (
			traceIDs, spanIDs, parents, ops, kinds, statuses, peers = make([]string, n), make([]string, n), make([]*string, n), make([]string, n), make([]string, n), make([]string, n), make([]*string, n)
			svc                                                     = make([]int32, n)
			starts, ends                                            = make([]time.Time, n), make([]time.Time, n)
			httpStatus                                              = make([]*int32, n)
			attrs, versions, messages                               = make([]*string, n), make([]*string, n), make([]*string, n)
		)
		for i, sp := range b.Spans {
			traceIDs[i], spanIDs[i], ops[i], kinds[i], statuses[i] = sp.TraceID, sp.SpanID, sp.Operation, sp.Kind, sp.Status
			svc[i] = ids[telemetry.ServiceKey(sp.Service, sp.Environment)]
			starts[i], ends[i] = sp.StartTime, sp.EndTime
			parents[i] = nullable(sp.ParentSpanID)
			peers[i] = nullable(peerKey(sp))
			versions[i], messages[i] = nullable(sp.Version), nullable(sp.StatusMessage)
			if sp.HTTPStatus != 0 {
				v := int32(sp.HTTPStatus)
				httpStatus[i] = &v
			}
			attrs[i] = jsonOrNil(sp.Attributes)
		}
		// unnest turns parallel arrays into rows: one round trip for the batch.
		res.SpansInserted, err = insert(ctx, tx, stored, `
			INSERT INTO spans (trace_id, span_id, parent_span_id, service_id, operation, kind,
			                   start_time, end_time, status, http_status, peer_service, attributes, version, status_message)
			SELECT * FROM unnest($1::text[], $2::text[], $3::text[], $4::int[], $5::text[], $6::text[],
			                     $7::timestamptz[], $8::timestamptz[], $9::text[], $10::int[], $11::text[], $12::jsonb[],
			                     $13::text[], $14::text[])
			ON CONFLICT (trace_id, span_id) DO NOTHING RETURNING 'span:' || trace_id || ':' || span_id`,
			traceIDs, spanIDs, parents, svc, ops, kinds, starts, ends, statuses, httpStatus, peers, attrs, versions, messages)
		if err != nil {
			return res, fmt.Errorf("spans: %w", err)
		}
	}

	if n := len(b.Logs); n > 0 {
		var (
			eventIDs, levels, msgs = make([]string, n), make([]string, n), make([]string, n)
			svc                    = make([]int32, n)
			ts                     = make([]time.Time, n)
			traceIDs, spanIDs      = make([]*string, n), make([]*string, n)
			attrs                  = make([]*string, n)
		)
		for i, l := range b.Logs {
			eventIDs[i], levels[i], msgs[i] = l.EventID, l.Level, l.Message
			svc[i], ts[i] = ids[telemetry.ServiceKey(l.Service, l.Environment)], l.Timestamp
			traceIDs[i], spanIDs[i] = nullable(l.TraceID), nullable(l.SpanID)
			attrs[i] = jsonOrNil(l.Attributes)
		}
		res.LogsInserted, err = insert(ctx, tx, stored, `
			INSERT INTO logs (event_id, recorded_at, service_id, level, message, trace_id, span_id, attributes)
			SELECT * FROM unnest($1::text[], $2::timestamptz[], $3::int[], $4::text[], $5::text[],
			                     $6::text[], $7::text[], $8::jsonb[])
			ON CONFLICT (event_id) DO NOTHING RETURNING 'log:' || event_id`,
			eventIDs, ts, svc, levels, msgs, traceIDs, spanIDs, attrs)
		if err != nil {
			return res, fmt.Errorf("logs: %w", err)
		}
	}

	if err := writeExceptions(ctx, tx, b, ids, stored); err != nil {
		return res, fmt.Errorf("exceptions: %w", err)
	}
	if err := markVersions(ctx, tx, b, ids); err != nil {
		return res, fmt.Errorf("versions: %w", err)
	}
	if err := markWindows(ctx, tx, b, ids); err != nil {
		return res, fmt.Errorf("metric windows: %w", err)
	}
	return res, nil
}

// peerKey is the service a client span called. A service in staging calls the
// other services, and the database, of staging.
func peerKey(s telemetry.Span) string {
	if s.PeerService == "" {
		return ""
	}
	return telemetry.ServiceKey(s.PeerService, s.Environment)
}

// insert runs an INSERT that returns the evidence ID of each row it added,
// and notes those in stored.
func insert(ctx context.Context, tx pgx.Tx, stored map[string]bool, sql string, args ...any) (int64, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return 0, err
	}
	var id string
	tag, err := pgx.ForEachRow(rows, []any{&id}, func() error {
		stored[id] = true
		return nil
	})
	return tag.RowsAffected(), err
}

// writeExceptions stores the errors recorded on spans and logs that this
// batch added. Whoever repeats the ID of a stored one cannot add to it.
func writeExceptions(ctx context.Context, tx pgx.Tx, b *telemetry.Batch, ids map[string]int32, stored map[string]bool) error {
	var sources, types, messages, stacks []string
	var seqs []int16
	var svcs []int32
	var times []time.Time
	var traceIDs, spanIDs []*string
	add := func(source string, seq int, svc int32, at time.Time, traceID, spanID string, x telemetry.Exception) {
		if !stored[source] {
			return
		}
		if !x.Time.IsZero() {
			at = x.Time
		}
		sources, seqs, svcs, times = append(sources, source), append(seqs, int16(seq)), append(svcs, svc), append(times, at)
		traceIDs, spanIDs = append(traceIDs, nullable(traceID)), append(spanIDs, nullable(spanID))
		types, messages, stacks = append(types, x.Type), append(messages, x.Message), append(stacks, x.Stacktrace)
	}
	for _, s := range b.Spans {
		for i, x := range s.Exceptions {
			add(SpanEvidenceID(s.TraceID, s.SpanID), i, ids[telemetry.ServiceKey(s.Service, s.Environment)], s.EndTime, s.TraceID, s.SpanID, x)
		}
	}
	for _, l := range b.Logs {
		if l.Exception != nil {
			add(LogEvidenceID(l.EventID), 0, ids[telemetry.ServiceKey(l.Service, l.Environment)], l.Timestamp, l.TraceID, l.SpanID, *l.Exception)
		}
	}
	if len(sources) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO exceptions (source_id, seq, recorded_at, service_id, trace_id, span_id, type, message, stacktrace)
		SELECT * FROM unnest($1::text[], $2::smallint[], $3::timestamptz[], $4::int[], $5::text[], $6::text[], $7::text[], $8::text[], $9::text[])
		ON CONFLICT (source_id, seq) DO NOTHING`, sources, seqs, times, svcs, traceIDs, spanIDs, types, messages, stacks)
	return err
}

const (
	// versionGap is how long a version has to be gone, with another one in
	// its place, before seeing it again counts as a release (a rollback).
	// Until then both are running, as they do while a release rolls out.
	versionGap = 5 * time.Minute
	// versionStep is how far last_seen may lag. Without it every batch would
	// wait for the row lock of the one before.
	versionStep = 30 * time.Second
)

// markVersions records which versions of each service the batch came from.
func markVersions(ctx context.Context, tx pgx.Tx, b *telemetry.Batch, ids map[string]int32) error {
	type key struct {
		svc     int32
		version string
	}
	at := map[key]int{}
	var svcs []int32
	var versions []string
	var first, last []time.Time
	for _, s := range b.Spans {
		if s.Version == "" {
			continue
		}
		k := key{ids[telemetry.ServiceKey(s.Service, s.Environment)], s.Version}
		i, ok := at[k]
		if !ok {
			at[k] = len(svcs)
			svcs, versions = append(svcs, k.svc), append(versions, k.version)
			first, last = append(first, s.StartTime), append(last, s.StartTime)
			continue
		}
		if s.StartTime.Before(first[i]) {
			first[i] = s.StartTime
		}
		if s.StartTime.After(last[i]) {
			last[i] = s.StartTime
		}
	}
	if len(svcs) == 0 {
		return nil
	}
	args := []any{svcs, versions, first, last, versionGap.Seconds()}
	// Most batches bring nothing new, and so lock nothing.
	var news bool
	if err := tx.QueryRow(ctx, latestRuns+`
		SELECT EXISTS (SELECT 1 FROM b LEFT JOIN run USING (service_id, version)
		    WHERE run.since IS NULL OR b.last > run.last_seen + $6::float8 * interval '1 second'
		       OR (b.first < run.since AND b.first > run.since - gap))`, append(args, versionStep.Seconds())...).Scan(&news); err != nil || !news {
		return err
	}
	// One batch at a time per service, so that a release is recorded once.
	if _, err := tx.Exec(ctx, `SELECT 1 FROM services WHERE service_id = ANY ($1) ORDER BY service_id FOR NO KEY UPDATE`, svcs); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, latestRuns+`
		INSERT INTO service_versions (service_id, version, since, last_seen)
		SELECT service_id, version, b.first, b.last FROM b LEFT JOIN run USING (service_id, version)
		WHERE run.since IS NULL OR (b.first > run.last_seen + gap AND EXISTS (
		    SELECT 1 FROM service_versions o WHERE o.service_id = run.service_id AND o.version <> run.version AND o.last_seen > run.last_seen))`, args...); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, latestRuns+`
		UPDATE service_versions v
		SET last_seen = greatest(v.last_seen, b.last),
		    since = CASE WHEN b.first < v.since AND b.first > v.since - gap THEN b.first ELSE v.since END
		FROM b JOIN run USING (service_id, version)
		WHERE v.service_id = run.service_id AND v.version = run.version AND v.since = run.since`, args...)
	return err
}

// latestRuns is the versions in a batch (b), and for each of them the last
// time it began to run (run).
const latestRuns = `
		WITH b AS (
		    SELECT *, $5::float8 * interval '1 second' AS gap
		    FROM unnest($1::int[], $2::text[], $3::timestamptz[], $4::timestamptz[]) AS u(service_id, version, first, last)
		), run AS (
		    SELECT DISTINCT ON (service_id, version) v.service_id, v.version, v.since, v.last_seen
		    FROM service_versions v JOIN b USING (service_id, version)
		    ORDER BY service_id, version, v.since DESC
		)`

// upsertServices makes sure every service (and called peer) has an ID.
// Names are sorted so concurrent workers lock rows in the same order,
// which avoids deadlocks.
func upsertServices(ctx context.Context, tx pgx.Tx, b *telemetry.Batch) (map[string]int32, error) {
	seen := map[string]bool{}
	for _, s := range b.Spans {
		seen[telemetry.ServiceKey(s.Service, s.Environment)] = true
		if s.PeerService != "" {
			seen[peerKey(s)] = true
		}
	}
	for _, l := range b.Logs {
		seen[telemetry.ServiceKey(l.Service, l.Environment)] = true
	}
	names := make([]string, 0, len(seen))
	for n := range seen {
		names = append(names, n)
	}
	sort.Strings(names)

	ids := make(map[string]int32, len(names))
	lookup := func(names []string) error {
		rows, err := tx.Query(ctx, `SELECT service_id, name FROM services WHERE name = ANY ($1)`, names)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id int32
			var name string
			if err := rows.Scan(&id, &name); err != nil {
				return err
			}
			ids[name] = id
		}
		return rows.Err()
	}
	// Nearly always every name is known. Inserting them anyway would use up
	// an ID per name per batch, even with ON CONFLICT DO NOTHING, and run the
	// 32-bit sequence dry.
	if err := lookup(names); err != nil || len(ids) == len(names) {
		return ids, err
	}
	missing := slices.DeleteFunc(names, func(n string) bool { _, ok := ids[n]; return ok })
	// DO NOTHING (not DO UPDATE) so that concurrent batches for the same
	// service don't queue up behind one another's row lock on services.
	if _, err := tx.Exec(ctx, `
		INSERT INTO services (name) SELECT unnest($1::text[])
		ON CONFLICT (name) DO NOTHING`, missing); err != nil {
		return nil, err
	}
	return ids, lookup(missing)
}

// markWindows records each (service, 30s window) that got a server span.
func markWindows(ctx context.Context, tx pgx.Tx, b *telemetry.Batch, ids map[string]int32) error {
	type key struct {
		svc   int32
		start time.Time
	}
	touched := map[key]bool{}
	var svcs []int32
	var starts []time.Time
	for _, s := range b.Spans {
		k := key{ids[telemetry.ServiceKey(s.Service, s.Environment)], s.StartTime.UTC().Truncate(WindowSize)}
		if s.Kind == telemetry.KindServer && !touched[k] {
			touched[k] = true
			svcs, starts = append(svcs, k.svc), append(starts, k.start)
		}
	}
	if len(svcs) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `INSERT INTO stale_windows (service_id, window_start) SELECT * FROM unnest($1::int[], $2::timestamptz[])`, svcs, starts)
	return err
}

// recomputeLock is the advisory lock that lets one process recompute at a time.
const recomputeLock = 7231001

// RecomputeMetrics rebuilds every stale metric window from all of its raw
// spans, and returns how many it rebuilt. Rebuilding, rather than adding to
// a counter, keeps the numbers right however often a batch is retried.
//
// Doing it here instead of once per batch is what lets ingestion keep up: a
// busy window gets hundreds of batches, and each rebuild reads the whole
// window. See benchmarks/README.md.
func (s *Store) RecomputeMetrics(ctx context.Context) (int64, error) {
	var n int64
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// Two overlapping recomputes could finish in the wrong order and leave
		// the older numbers, so a second process skips its turn.
		var mine bool
		if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock($1)`, recomputeLock).Scan(&mine); err != nil || !mine {
			return err
		}
		// Take the marks first and read the spans in a second statement. Any
		// mark taken here was committed together with its spans, so the second
		// statement sees them. If this fails, the marks roll back too.
		rows, err := tx.Query(ctx, `
			WITH taken AS (DELETE FROM stale_windows RETURNING service_id, window_start)
			SELECT DISTINCT service_id, window_start FROM taken`)
		if err != nil {
			return err
		}
		var svcs []int32
		var starts []time.Time
		for rows.Next() {
			var svc int32
			var start time.Time
			if err := rows.Scan(&svc, &start); err != nil {
				return err
			}
			svcs, starts = append(svcs, svc), append(starts, start)
		}
		if err := rows.Err(); err != nil || len(svcs) == 0 {
			return err
		}
		tag, err := tx.Exec(ctx, `
			INSERT INTO metric_windows (service_id, window_start, request_count, error_count, p50_ms, p95_ms, updated_at)
			SELECT w.service_id, w.window_start,
			       count(s.*),
			       count(s.*) FILTER (WHERE s.status = 'error'),
			       percentile_cont(0.5)  WITHIN GROUP (ORDER BY s.duration_ms),
			       percentile_cont(0.95) WITHIN GROUP (ORDER BY s.duration_ms),
			       now()
			FROM unnest($1::int[], $2::timestamptz[]) AS w(service_id, window_start)
			JOIN spans s ON s.service_id = w.service_id
			            AND s.kind = 'server'
			            AND s.start_time >= w.window_start
			            AND s.start_time <  w.window_start + interval '30 seconds'
			GROUP BY w.service_id, w.window_start
			ORDER BY w.service_id, w.window_start -- the detector locks rows in this order too
			ON CONFLICT (service_id, window_start) DO UPDATE SET
			    request_count = EXCLUDED.request_count,
			    error_count   = EXCLUDED.error_count,
			    p50_ms        = EXCLUDED.p50_ms,
			    p95_ms        = EXCLUDED.p95_ms,
			    updated_at    = now()`, svcs, starts)
		n = tag.RowsAffected()
		return err
	})
	return n, err
}

func nullable(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func jsonOrNil(m map[string]string) *string {
	if len(m) == 0 {
		return nil
	}
	b, _ := json.Marshal(m)
	s := string(b)
	return &s
}

// metricsRetention is the least time metric windows are kept. They are small
// (about 3,000 rows per service and day), and the charts of an incident should
// outlive the raw telemetry.
const metricsRetention = 14 * 24 * time.Hour

// Prune deletes raw telemetry older than retention, and old metric windows.
func (s *Store) Prune(ctx context.Context, retention time.Duration) error {
	for _, q := range []struct {
		sql string
		age time.Duration
	}{
		{`DELETE FROM spans WHERE start_time < now() - $1::float8 * interval '1 second'`, retention},
		{`DELETE FROM logs WHERE recorded_at < now() - $1::float8 * interval '1 second'`, retention},
		{`DELETE FROM exceptions WHERE recorded_at < now() - $1::float8 * interval '1 second'`, retention},
		{`DELETE FROM service_versions WHERE last_seen < now() - $1::float8 * interval '1 second'`, max(retention, metricsRetention)},
		{`DELETE FROM metric_windows WHERE window_start < now() - $1::float8 * interval '1 second'`, max(retention, metricsRetention)},
	} {
		if _, err := s.pool.Exec(ctx, q.sql, q.age.Seconds()); err != nil {
			return err
		}
	}
	return nil
}
