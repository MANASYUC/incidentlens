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

	if n := len(b.Spans); n > 0 {
		var (
			traceIDs, spanIDs, parents, ops, kinds, statuses, peers = make([]string, n), make([]string, n), make([]*string, n), make([]string, n), make([]string, n), make([]string, n), make([]*string, n)
			svc                                                     = make([]int32, n)
			starts, ends                                            = make([]time.Time, n), make([]time.Time, n)
			httpStatus                                              = make([]*int32, n)
			attrs                                                   = make([]*string, n)
		)
		for i, sp := range b.Spans {
			traceIDs[i], spanIDs[i], ops[i], kinds[i], statuses[i] = sp.TraceID, sp.SpanID, sp.Operation, sp.Kind, sp.Status
			svc[i] = ids[sp.Service]
			starts[i], ends[i] = sp.StartTime, sp.EndTime
			parents[i] = nullable(sp.ParentSpanID)
			peers[i] = nullable(sp.PeerService)
			if sp.HTTPStatus != 0 {
				v := int32(sp.HTTPStatus)
				httpStatus[i] = &v
			}
			attrs[i] = jsonOrNil(sp.Attributes)
		}
		// unnest turns parallel arrays into rows: one round trip for the batch.
		tag, err := tx.Exec(ctx, `
			INSERT INTO spans (trace_id, span_id, parent_span_id, service_id, operation, kind,
			                   start_time, end_time, status, http_status, peer_service, attributes)
			SELECT * FROM unnest($1::text[], $2::text[], $3::text[], $4::int[], $5::text[], $6::text[],
			                     $7::timestamptz[], $8::timestamptz[], $9::text[], $10::int[], $11::text[], $12::jsonb[])
			ON CONFLICT (trace_id, span_id) DO NOTHING`,
			traceIDs, spanIDs, parents, svc, ops, kinds, starts, ends, statuses, httpStatus, peers, attrs)
		if err != nil {
			return res, fmt.Errorf("spans: %w", err)
		}
		res.SpansInserted = tag.RowsAffected()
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
			svc[i], ts[i] = ids[l.Service], l.Timestamp
			traceIDs[i], spanIDs[i] = nullable(l.TraceID), nullable(l.SpanID)
			attrs[i] = jsonOrNil(l.Attributes)
		}
		tag, err := tx.Exec(ctx, `
			INSERT INTO logs (event_id, recorded_at, service_id, level, message, trace_id, span_id, attributes)
			SELECT * FROM unnest($1::text[], $2::timestamptz[], $3::int[], $4::text[], $5::text[],
			                     $6::text[], $7::text[], $8::jsonb[])
			ON CONFLICT (event_id) DO NOTHING`,
			eventIDs, ts, svc, levels, msgs, traceIDs, spanIDs, attrs)
		if err != nil {
			return res, fmt.Errorf("logs: %w", err)
		}
		res.LogsInserted = tag.RowsAffected()
	}

	if err := markWindows(ctx, tx, b, ids); err != nil {
		return res, fmt.Errorf("metric windows: %w", err)
	}
	return res, nil
}

// upsertServices makes sure every service (and called peer) has an ID.
// Names are sorted so concurrent workers lock rows in the same order,
// which avoids deadlocks.
func upsertServices(ctx context.Context, tx pgx.Tx, b *telemetry.Batch) (map[string]int32, error) {
	seen := map[string]bool{}
	for _, s := range b.Spans {
		seen[s.Service] = true
		if s.PeerService != "" {
			seen[s.PeerService] = true
		}
	}
	for _, l := range b.Logs {
		seen[l.Service] = true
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
		k := key{ids[s.Service], s.StartTime.UTC().Truncate(WindowSize)}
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
		{`DELETE FROM metric_windows WHERE window_start < now() - $1::float8 * interval '1 second'`, max(retention, metricsRetention)},
	} {
		if _, err := s.pool.Exec(ctx, q.sql, q.age.Seconds()); err != nil {
			return err
		}
	}
	return nil
}
