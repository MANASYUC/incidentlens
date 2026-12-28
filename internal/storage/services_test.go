package storage

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/MANASYUC/incidentlens/internal/telemetry"
	"github.com/MANASYUC/incidentlens/internal/testdb"
)

// services.service_id is a 32-bit sequence. INSERT … ON CONFLICT takes a
// number from it even when the row exists, so known names must not be
// inserted again with every batch.
func TestKnownServicesUseUpNoIDs(t *testing.T) {
	pool := testdb.New(t)
	ctx := context.Background()
	now := time.Now().UTC()
	write := func(trace string, names ...string) {
		t.Helper()
		var b telemetry.Batch
		for i, n := range names {
			b.Spans = append(b.Spans, telemetry.Span{TraceID: trace, SpanID: string(rune('a' + i)), Service: n, Operation: "op",
				Kind: telemetry.KindServer, StartTime: now, EndTime: now, Status: telemetry.StatusOK})
		}
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { _, err := WriteBatch(ctx, tx, &b); return err }); err != nil {
			t.Fatal(err)
		}
	}
	write("t1", "checkout", "payment")
	for i := range 50 {
		write("u"+string(rune('A'+i)), "checkout", "payment")
	}
	write("t2", "payment", "inventory", "checkout")
	var id int
	if err := pool.QueryRow(ctx, `SELECT service_id FROM services WHERE name = 'inventory'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if id != 3 {
		t.Errorf("the third service got ID %d, want 3", id)
	}
	var n int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM spans s JOIN services USING (service_id) WHERE trace_id = 't2'`).Scan(&n)
	if n != 3 {
		t.Errorf("%d of 3 spans stored with a service", n)
	}
}

func TestServicesListsOnlyWhatIsStillThere(t *testing.T) {
	pool := testdb.New(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `
		INSERT INTO services (name) VALUES ('checkout'), ('demo-db'), ('retired'), ('retired-with-incident');
		INSERT INTO spans (trace_id, span_id, service_id, operation, kind, start_time, end_time, status, peer_service)
		SELECT 't', 'a', service_id, 'SELECT', 'client', now() - interval '1 minute', now(), 'ok', 'demo-db' FROM services WHERE name = 'checkout';
		INSERT INTO incidents (fingerprint, service_id, status, title, opened_at, updated_at, first_window, last_window)
		SELECT 'x', service_id, 'open', 'x', now(), now(), now(), now() FROM services WHERE name = 'retired-with-incident'`); err != nil {
		t.Fatal(err)
	}
	out, err := New(pool).Services(ctx, time.Now().Add(-15*time.Minute), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, s := range out {
		got[s.Name] = s.Instrumented
	}
	if len(got) != 3 || !got["checkout"] || got["demo-db"] {
		t.Errorf("services = %v, want checkout, its dependency demo-db, and the one with an incident", got)
	}
	if _, ok := got["retired"]; ok {
		t.Error("a service without any telemetry is still listed")
	}
}
