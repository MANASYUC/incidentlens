// Package storage reads and writes IncidentLens telemetry in PostgreSQL.
package storage

import (
	"context"
	"encoding/json"
	"fmt"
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
	SpansInserted   int64
	LogsInserted    int64
	WindowsComputed int64
}

// WriteBatch persists a batch inside tx. Inserts use ON CONFLICT DO NOTHING
// on the natural keys (trace_id+span_id, event_id), so writing the same
// batch twice stores each item once. Afterwards, every metric window that
// received a server span is recomputed from the raw spans, which keeps the
// derived numbers correct no matter how often a batch is retried.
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

	n, err := recomputeWindows(ctx, tx, b, ids)
	if err != nil {
		return res, fmt.Errorf("metric windows: %w", err)
	}
	res.WindowsComputed = n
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

	// DO NOTHING (not DO UPDATE) so that concurrent batches for the same
	// service don't queue up behind one another's row lock on services.
	if _, err := tx.Exec(ctx, `
		INSERT INTO services (name) SELECT unnest($1::text[])
		ON CONFLICT (name) DO NOTHING`, names); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT service_id, name FROM services WHERE name = ANY ($1)`, names)
	if err != nil {
		return nil, err
	}
	ids := make(map[string]int32, len(names))
	for rows.Next() {
		var id int32
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		ids[name] = id
	}
	return ids, rows.Err()
}

// recomputeWindows rebuilds each (service, 30s window) touched by a server
// span in this batch, from all raw spans in that window.
func recomputeWindows(ctx context.Context, tx pgx.Tx, b *telemetry.Batch, ids map[string]int32) (int64, error) {
	type key struct {
		svc   int32
		start time.Time
	}
	touched := map[key]bool{}
	for _, s := range b.Spans {
		if s.Kind == telemetry.KindServer {
			touched[key{ids[s.Service], s.StartTime.UTC().Truncate(WindowSize)}] = true
		}
	}
	if len(touched) == 0 {
		return 0, nil
	}
	keys := make([]key, 0, len(touched))
	for k := range touched {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].svc != keys[j].svc {
			return keys[i].svc < keys[j].svc
		}
		return keys[i].start.Before(keys[j].start)
	})
	svcs := make([]int32, len(keys))
	starts := make([]time.Time, len(keys))
	locks := make([]int64, len(keys))
	for i, k := range keys {
		svcs[i], starts[i] = k.svc, k.start
		locks[i] = int64(k.svc)<<32 | k.start.Unix()/int64(WindowSize/time.Second)
	}

	// Two workers writing spans for the same window at once could each
	// compute counts without the other's uncommitted spans, and the last
	// writer would win with a number that is too low. A transaction-scoped
	// advisory lock per window serializes the recompute. It is taken in its
	// own statement so the recompute statement below starts after the lock
	// is held and sees the previous holder's committed spans. Keys are sorted
	// so two transactions never wait on each other in a cycle.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(k) FROM unnest($1::bigint[]) AS k`, locks); err != nil {
		return 0, err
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
		ON CONFLICT (service_id, window_start) DO UPDATE SET
		    request_count = EXCLUDED.request_count,
		    error_count   = EXCLUDED.error_count,
		    p50_ms        = EXCLUDED.p50_ms,
		    p95_ms        = EXCLUDED.p95_ms,
		    updated_at    = now()`, svcs, starts)
	return tag.RowsAffected(), err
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

// Prune deletes raw telemetry and windows older than retention.
func (s *Store) Prune(ctx context.Context, retention time.Duration) error {
	secs := retention.Seconds()
	for _, q := range []string{
		`DELETE FROM spans WHERE start_time < now() - $1::float8 * interval '1 second'`,
		`DELETE FROM logs WHERE recorded_at < now() - $1::float8 * interval '1 second'`,
		`DELETE FROM metric_windows WHERE window_start < now() - $1::float8 * interval '1 second'`,
	} {
		if _, err := s.pool.Exec(ctx, q, secs); err != nil {
			return err
		}
	}
	return nil
}
