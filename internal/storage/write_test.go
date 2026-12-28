package storage

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/MANASYUC/incidentlens/internal/telemetry"
	"github.com/MANASYUC/incidentlens/internal/testdb"
)

func write(t *testing.T, s *Store, b telemetry.Batch) {
	t.Helper()
	b.SchemaVersion, b.BatchID = telemetry.SchemaVersion, "b"
	if err := b.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(context.Background(), s.Pool(), func(tx pgx.Tx) error {
		_, err := WriteBatch(context.Background(), tx, &b)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func request(trace int, service, env, version string, at time.Time) telemetry.Span {
	return telemetry.Span{TraceID: fmt.Sprintf("%032x", trace), SpanID: fmt.Sprintf("%016x", 1), Service: service, Environment: env,
		Version: version, Operation: "GET /", Kind: telemetry.KindServer, StartTime: at, EndTime: at.Add(time.Millisecond), Status: telemetry.StatusOK}
}

func TestExceptionsAreStoredOnceAndReadWithTheTrace(t *testing.T) {
	s := New(testdb.New(t))
	at := time.Now().UTC().Truncate(time.Millisecond).Add(-time.Minute)
	sp := request(1, "checkout", "", "", at)
	sp.Status, sp.StatusMessage = telemetry.StatusError, "could not charge"
	sp.Exceptions = []telemetry.Exception{
		{Type: "Timeout", Message: "no answer", Stacktrace: "at pay()", Time: at.Add(time.Millisecond)},
		{Message: "gave up"}, // no time of its own
	}
	lg := telemetry.Log{EventID: "e1", Timestamp: at, Service: "checkout", Level: "error", Message: "request failed",
		TraceID: sp.TraceID, SpanID: sp.SpanID, Exception: &telemetry.Exception{Type: "ValueError", Message: "no such order", Stacktrace: "Traceback"}}
	batch := telemetry.Batch{Spans: []telemetry.Span{sp}, Logs: []telemetry.Log{lg}}
	write(t, s, batch)
	write(t, s, batch) // a retry

	tr, err := s.TraceByID(context.Background(), sp.TraceID)
	if err != nil {
		t.Fatal(err)
	}
	if m := tr.Spans[0].StatusMessage; m == nil || *m != "could not charge" {
		t.Errorf("status message = %v", m)
	}
	if len(tr.Exceptions) != 3 {
		t.Fatalf("exceptions = %+v, want 3", tr.Exceptions)
	}
	bySource := map[string][]string{}
	for _, x := range tr.Exceptions {
		bySource[x.ID] = append(bySource[x.ID], x.Type+"/"+x.Message+"/"+x.Stacktrace)
		if x.Service != "checkout" || x.SpanID == nil || *x.SpanID != sp.SpanID || x.RecordedAt.IsZero() {
			t.Errorf("exception = %+v", x)
		}
	}
	if got := fmt.Sprint(bySource[SpanEvidenceID(sp.TraceID, sp.SpanID)]); got != "[Timeout/no answer/at pay() /gave up/]" {
		t.Errorf("span exceptions = %s", got)
	}
	if got := fmt.Sprint(bySource["log:e1"]); got != "[ValueError/no such order/Traceback]" {
		t.Errorf("log exceptions = %s", got)
	}
	if x := tr.Logs[0].Exception; x == nil || x.Type != "ValueError" || x.Stacktrace != "Traceback" {
		t.Errorf("log exception = %+v", x)
	}
}

// Whoever may send telemetry must not be able to add an error to a request
// or a log that is already stored.
func TestExceptionsCannotBeAddedToStoredRecords(t *testing.T) {
	s := New(testdb.New(t))
	at := time.Now().UTC().Add(-time.Minute)
	lg := telemetry.Log{EventID: "e1", Timestamp: at, Service: "checkout", Level: "info", Message: "paid"}
	write(t, s, telemetry.Batch{Spans: []telemetry.Span{request(1, "checkout", "", "", at)}, Logs: []telemetry.Log{lg}})

	forged := request(1, "other", "", "", at)
	forged.Exceptions = []telemetry.Exception{{Type: "Forged"}}
	lg.Exception = &telemetry.Exception{Type: "Forged"}
	fresh := request(2, "other", "", "", at)
	fresh.Exceptions = []telemetry.Exception{{Type: "Real"}}
	write(t, s, telemetry.Batch{Spans: []telemetry.Span{forged, fresh}, Logs: []telemetry.Log{lg}})

	rows, err := s.Pool().Query(t.Context(), `SELECT type FROM exceptions`)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := pgx.CollectRows(rows, pgx.RowTo[string]); err != nil || len(got) != 1 || got[0] != "Real" {
		t.Errorf("stored exceptions = %v, %v, want only the one of the new span", got, err)
	}
}

func TestEnvironmentsAreSeparateServices(t *testing.T) {
	s := New(testdb.New(t))
	ctx, at := context.Background(), time.Now().UTC().Add(-time.Minute)
	call := request(3, "checkout", "staging", "", at)
	call.Kind, call.PeerService = telemetry.KindClient, "orders-db"
	write(t, s, telemetry.Batch{
		Spans: []telemetry.Span{request(1, "checkout", "production", "", at), request(2, "checkout", "staging", "", at), call},
		Logs:  []telemetry.Log{{EventID: "e1", Timestamp: at, Service: "checkout", Environment: "staging", Level: "info", Message: "hi"}},
	})
	list, err := s.Services(ctx, at.Add(-time.Minute), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	got := ""
	for _, sv := range list {
		got += fmt.Sprintf("%s in %q: %d; ", sv.Name, sv.Environment, sv.Requests)
	}
	if want := `checkout in "": 1; checkout@staging in "staging": 1; orders-db@staging in "staging": 0; `; got != want {
		t.Errorf("services = %s\nwant       %s", got, want)
	}
	logs, err := s.Logs(ctx, LogFilter{From: at.Add(-time.Minute), To: time.Now(), Service: "checkout@staging", Limit: 10})
	if err != nil || len(logs) != 1 {
		t.Errorf("staging logs = %+v, %v", logs, err)
	}
}

func TestVersionHistory(t *testing.T) {
	s := New(testdb.New(t))
	ctx, t0 := context.Background(), time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	trace := 0
	send := func(minute int, version string) {
		trace++
		write(t, s, telemetry.Batch{Spans: []telemetry.Span{request(trace, "checkout", "", version, t0.Add(time.Duration(minute)*time.Minute))}})
	}
	history := func() string {
		t.Helper()
		vs, err := s.Versions(ctx, "checkout")
		if err != nil {
			t.Fatal(err)
		}
		out := ""
		for _, v := range vs {
			out += fmt.Sprintf("%s from %.0f to %.0f; ", v.Version, v.Since.Sub(t0).Minutes(), v.LastSeen.Sub(t0).Minutes())
		}
		return out
	}
	send(0, "")
	send(1, "1.0")
	send(5, "1.0")
	if got := history(); got != "1.0 from 1 to 5; " {
		t.Errorf("one version: %s", got)
	}
	send(6, "1.1")
	send(7, "1.0") // both run while the new version is rolled out
	send(9, "1.1")
	if got := history(); got != "1.1 from 6 to 9; 1.0 from 1 to 7; " {
		t.Errorf("after a release: %s", got)
	}
	// Going back to 1.0 is a release too.
	send(20, "1.0")
	send(21, "1.0")
	if got := history(); got != "1.0 from 20 to 21; 1.1 from 6 to 9; 1.0 from 1 to 7; " {
		t.Errorf("after a rollback: %s", got)
	}
	send(8, "1.0") // late telemetry changes nothing
	if got := history(); got != "1.0 from 20 to 21; 1.1 from 6 to 9; 1.0 from 1 to 7; " {
		t.Errorf("after a late span: %s", got)
	}
}

// A release that was taken back within minutes leaves the old version running,
// though the new one is the last that began.
func TestCurrentVersionAfterAQuickRollback(t *testing.T) {
	s := New(testdb.New(t))
	ctx, t0 := context.Background(), time.Now().UTC().Add(-30*time.Minute)
	for i, v := range []string{"1.0", "1.0", "1.1", "1.1", "1.0", "1.0", "1.0"} {
		write(t, s, telemetry.Batch{Spans: []telemetry.Span{request(i, "checkout", "", v, t0.Add(time.Duration(i)*time.Minute))}})
	}
	list, err := s.Services(ctx, t0.Add(-time.Minute), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if v := list[0].Version; v == nil || *v != "1.0" {
		t.Errorf("version = %v, want 1.0", v)
	}
}

// Many workers see a new version at the same moment. It is one release.
func TestConcurrentBatchesRecordOneRelease(t *testing.T) {
	s := New(testdb.New(t))
	at := time.Now().UTC().Add(-time.Minute)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			write(t, s, telemetry.Batch{Spans: []telemetry.Span{request(i, "checkout", "", "2.0", at.Add(time.Duration(i)*time.Second))}})
		})
	}
	wg.Wait()
	vs, err := s.Versions(context.Background(), "checkout")
	if err != nil || len(vs) != 1 || !vs[0].Since.Equal(at.Truncate(time.Microsecond)) {
		t.Errorf("versions = %+v, %v; want one since %s", vs, err, at)
	}
}
