package storage

import (
	"context"
	"fmt"
	"math/rand/v2"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/MANASYUC/incidentlens/internal/testdb"
)

// tracesByGrouping is the original implementation: group every trace in the
// range, then filter and sort. It is slow and obviously right, so the fast
// one is checked against it.
func tracesByGrouping(ctx context.Context, pool *pgxpool.Pool, f TraceFilter) ([]string, error) {
	beforeTime, beforeID := f.Before.args()
	rows, err := pool.Query(ctx, `
		WITH t AS (
		    SELECT trace_id FROM spans WHERE start_time >= $1 AND start_time < $2 GROUP BY trace_id
		)
		SELECT sp.trace_id
		FROM t JOIN spans sp USING (trace_id) JOIN services sv USING (service_id)
		GROUP BY sp.trace_id
		HAVING ($3 = '' OR bool_or(sv.name = $3 AND sp.start_time >= $1 AND sp.start_time < $2))
		   AND (NOT $4 OR bool_or(sp.status = 'error' AND sp.start_time >= $1 AND sp.start_time < $2))
		   AND EXTRACT(EPOCH FROM max(sp.end_time) - min(sp.start_time)) * 1000 >= $5
		   AND ($6::timestamptz IS NULL OR (min(sp.start_time), sp.trace_id) < ($6, $7::text))
		ORDER BY min(sp.start_time) DESC, sp.trace_id DESC
		LIMIT $8`, f.From, f.To, f.Service, f.ErrorsOnly, f.MinDurationMs, beforeTime, beforeID, f.Limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func TestTracesMatchesGroupingEverything(t *testing.T) {
	pool := testdb.New(t)
	ctx := t.Context()
	rng := rand.New(rand.NewPCG(7, 7)) // fixed seed: the same data every run
	if _, err := pool.Exec(ctx, `INSERT INTO services (service_id, name) VALUES (1, 'web'), (2, 'pay'), (3, 'rare')`); err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	to := from.Add(15 * time.Minute)
	for i := range 600 {
		// Whole seconds make many equal start times. Some traces begin before
		// the range, and slow ones have spans minutes after their first.
		start := from.Add(time.Duration(rng.IntN(1000)-60) * time.Second)
		id := fmt.Sprintf("t%06d", rng.IntN(1000)*1000+i) // IDs that do not sort by time
		for j := range 1 + rng.IntN(4) {
			svc, status := 1+rng.IntN(2), "ok"
			if rng.IntN(40) == 0 {
				svc = 3
			}
			if rng.IntN(15) == 0 {
				status = "error"
			}
			st := start
			if j > 0 && rng.IntN(5) == 0 {
				st = start.Add(time.Duration(rng.IntN(120)) * time.Second)
			}
			if _, err := pool.Exec(ctx, `
				INSERT INTO spans (trace_id, span_id, service_id, operation, kind, start_time, end_time, status)
				VALUES ($1, $2, $3, 'op', 'server', $4, $5, $6)`,
				id, fmt.Sprint(j), svc, st, st.Add(time.Duration(rng.IntN(900))*time.Millisecond), status); err != nil {
				t.Fatal(err)
			}
		}
	}
	store := New(pool)
	for _, f := range []TraceFilter{
		{},
		{Service: "pay"},
		{Service: "rare"},
		{Service: "unknown"},
		{ErrorsOnly: true},
		{ErrorsOnly: true, Service: "rare"},
		{MinDurationMs: 500},
		{MinDurationMs: 60_000, Service: "web"},
	} {
		f.From, f.To, f.Limit = from, to, 25
		total := 0
		for page := 0; ; page++ {
			want, err := tracesByGrouping(ctx, pool, f)
			if err != nil {
				t.Fatal(err)
			}
			got, err := store.Traces(ctx, f)
			if err != nil {
				t.Fatal(err)
			}
			ids := []string{}
			for _, tr := range got {
				ids = append(ids, tr.TraceID)
			}
			if !reflect.DeepEqual(ids, want) {
				t.Fatalf("%+v page %d:\n got %v\nwant %v", f, page, ids, want)
			}
			total += len(got)
			if len(got) < f.Limit {
				break
			}
			last := got[len(got)-1]
			f.Before = &Cursor{Time: last.StartTime, ID: last.TraceID}
		}
		t.Logf("service=%q errors=%v min=%v: %d traces", f.Service, f.ErrorsOnly, f.MinDurationMs, total)
	}
}
