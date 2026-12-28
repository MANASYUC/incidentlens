package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/MANASYUC/incidentlens/internal/queue"
	"github.com/MANASYUC/incidentlens/internal/storage"
	"github.com/MANASYUC/incidentlens/internal/telemetry"
	"github.com/MANASYUC/incidentlens/internal/testdb"
	"github.com/MANASYUC/incidentlens/internal/worker"
)

func TestIngestAndQuery(t *testing.T) {
	pool := testdb.New(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	q, store := queue.New(pool), storage.New(pool)
	h := NewServer(pool, logger, "test").WithDeps(Deps{Store: store, Queue: q, IngestToken: "tok"}).Routes()

	now := time.Now().UTC().Add(-time.Minute)
	trace := strings.Repeat("ab", 16)
	batch := telemetry.Batch{SchemaVersion: 1, BatchID: "batch-1",
		Spans: []telemetry.Span{
			{TraceID: trace, SpanID: strings.Repeat("1", 16), Service: "checkout", Operation: "POST /checkout",
				Kind: "server", StartTime: now, EndTime: now.Add(50 * time.Millisecond), Status: "ok", HTTPStatus: 200},
			{TraceID: trace, SpanID: strings.Repeat("2", 16), ParentSpanID: strings.Repeat("1", 16), Service: "checkout",
				Operation: "POST payment", Kind: "client", PeerService: "payment",
				StartTime: now.Add(time.Millisecond), EndTime: now.Add(40 * time.Millisecond), Status: "ok"},
		},
		Logs: []telemetry.Log{{EventID: "e1", Timestamp: now, Service: "checkout", Level: "info", Message: "checkout completed", TraceID: trace}},
	}
	post := func(token string, b any) *httptest.ResponseRecorder {
		body, _ := json.Marshal(b)
		req := httptest.NewRequest(http.MethodPost, "/v1/telemetry/batches", bytes.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	if rec := post("", batch); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no token: %d", rec.Code)
	}
	rec := post("tok", batch)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("ingest: %d %s", rec.Code, rec.Body)
	}
	var ir IngestResponse
	_ = json.NewDecoder(rec.Body).Decode(&ir)
	if ir.Duplicate || ir.Accepted != 3 {
		t.Errorf("first ingest = %+v", ir)
	}
	rec = post("tok", batch)
	_ = json.NewDecoder(rec.Body).Decode(&ir)
	if rec.Code != http.StatusAccepted || !ir.Duplicate {
		t.Errorf("retry: %d %+v, want 202 duplicate", rec.Code, ir)
	}

	bad := batch
	bad.BatchID = "bad"
	bad.Spans = []telemetry.Span{{TraceID: "nope"}}
	rec = post("tok", bad)
	var eb ErrorBody
	_ = json.NewDecoder(rec.Body).Decode(&eb)
	if rec.Code != http.StatusUnprocessableEntity || len(eb.Error.Details) == 0 || eb.RequestID == "" {
		t.Errorf("invalid: %d %+v", rec.Code, eb)
	}

	// Process, then read it back through the query API.
	w := worker.New(worker.Config{}, q, store, logger)
	if _, err := w.ProcessOne(context.Background()); err != nil {
		t.Fatal(err)
	}
	get := func(path string, v any) int {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		_ = json.NewDecoder(rec.Body).Decode(v)
		return rec.Code
	}
	var tr storage.Trace
	if code := get("/v1/traces/"+trace, &tr); code != 200 || len(tr.Spans) != 2 || len(tr.Logs) != 1 {
		t.Errorf("trace: %d spans=%d logs=%d", code, len(tr.Spans), len(tr.Logs))
	}
	var g struct{ Edges []storage.Edge }
	if code := get("/v1/services/graph", &g); code != 200 || len(g.Edges) != 1 || g.Edges[0].To != "payment" {
		t.Errorf("graph: %d %+v", code, g.Edges)
	}
	var list struct{ Traces []storage.TraceSummary }
	if code := get("/v1/traces?service=checkout", &list); code != 200 || len(list.Traces) != 1 || !list.Traces[0].Complete {
		t.Errorf("traces: %d %+v", code, list.Traces)
	}
	if code := get(fmt.Sprintf("/v1/logs?minutes=%d", 400), &struct{}{}); code != http.StatusBadRequest {
		t.Errorf("range cap: %d, want 400", code)
	}
}

// Many events can share one timestamp. Paging must return each exactly once.
func TestPaginationKeepsRowsWithEqualTimestamps(t *testing.T) {
	pool := testdb.New(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	q, store := queue.New(pool), storage.New(pool)
	h := NewServer(pool, logger, "test").WithDeps(Deps{Store: store, Queue: q}).Routes()

	at := time.Now().UTC().Add(-time.Minute)
	b := telemetry.Batch{SchemaVersion: 1, BatchID: "ties"}
	for i := range 5 {
		b.Spans = append(b.Spans, telemetry.Span{TraceID: fmt.Sprintf("%032x", i+1), SpanID: fmt.Sprintf("%016x", i+1),
			Service: "checkout", Operation: "op", Kind: "server", StartTime: at, EndTime: at.Add(time.Millisecond), Status: "ok"})
		b.Logs = append(b.Logs, telemetry.Log{EventID: fmt.Sprintf("e%d", i), Timestamp: at, Service: "checkout", Level: "info", Message: "m"})
	}
	payload, _ := json.Marshal(b)
	if _, err := q.Enqueue(context.Background(), b.BatchID, payload, 10); err != nil {
		t.Fatal(err)
	}
	if _, err := worker.New(worker.Config{}, q, store, logger).ProcessOne(context.Background()); err != nil {
		t.Fatal(err)
	}

	for _, kind := range []string{"traces", "logs"} {
		seen, cursor := map[string]int{}, ""
		for page := 0; page < 10; page++ {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/"+kind+"?limit=2&cursor="+url.QueryEscape(cursor), nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("%s page %d: %d %s", kind, page, rec.Code, rec.Body)
			}
			var body struct {
				Traces     []storage.TraceSummary
				Logs       []storage.LogRow
				NextCursor *string `json:"next_cursor"`
			}
			if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			for _, x := range body.Traces {
				seen[x.TraceID]++
			}
			for _, x := range body.Logs {
				seen[x.EventID]++
			}
			if body.NextCursor == nil {
				break
			}
			cursor = *body.NextCursor
		}
		if len(seen) != 5 {
			t.Errorf("%s: paged through %d of 5 rows", kind, len(seen))
		}
		for id, n := range seen {
			if n != 1 {
				t.Errorf("%s: %s returned %d times", kind, id, n)
			}
		}
	}

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/logs?cursor=garbage", nil))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("bad cursor: %d, want 400", rec.Code)
	}
}

// Day 8 limits: an oversized body and text PostgreSQL cannot store are the
// client's fault, so they must be 4xx. A 503 would make producers retry.
func TestIngestRejectsUnstorableInput(t *testing.T) {
	pool := testdb.New(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	h := NewServer(pool, logger, "test").WithDeps(Deps{Queue: queue.New(pool)}).Routes()
	for name, tc := range map[string]struct {
		message string
		want    int
	}{
		"over 4 MiB": {strings.Repeat("x", MaxIngestBytes), http.StatusRequestEntityTooLarge},
		"NUL byte":   {"bad\x00text", http.StatusUnprocessableEntity},
	} {
		body, _ := json.Marshal(telemetry.Batch{SchemaVersion: 1, BatchID: "b", Logs: []telemetry.Log{
			{EventID: "e", Timestamp: time.Now(), Service: "checkout", Level: "info", Message: tc.message}}})
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/telemetry/batches", bytes.NewReader(body)))
		if rec.Code != tc.want {
			t.Errorf("%s: %d %s, want %d", name, rec.Code, rec.Body, tc.want)
		}
	}
}

// A full queue pushes back with 503 and Retry-After, and takes work again
// once there is room.
func TestIngestPushesBackWhenTheQueueIsFull(t *testing.T) {
	pool := testdb.New(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	q := queue.New(pool)
	q.MaxPending = 2
	h := NewServer(pool, logger, "test").WithDeps(Deps{Queue: q}).Routes()
	send := func(id string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(telemetry.Batch{SchemaVersion: 1, BatchID: id, Logs: []telemetry.Log{
			{EventID: id, Timestamp: time.Now(), Service: "checkout", Level: "info", Message: "m"}}})
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/telemetry/batches", bytes.NewReader(body)))
		return rec
	}
	for _, id := range []string{"a", "b"} {
		if rec := send(id); rec.Code != http.StatusAccepted {
			t.Fatalf("%s = %d", id, rec.Code)
		}
	}
	if rec := send("c"); rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" {
		t.Errorf("full queue = %d, Retry-After %q", rec.Code, rec.Header().Get("Retry-After"))
	}
	if _, err := worker.New(worker.Config{}, q, storage.New(pool), logger).ProcessOne(t.Context()); err != nil {
		t.Fatal(err)
	}
	if rec := send("c"); rec.Code != http.StatusAccepted {
		t.Errorf("after draining one = %d, want 202", rec.Code)
	}
}

func TestEnvironmentsAndVersionsInTheAPI(t *testing.T) {
	pool := testdb.New(t)
	store := storage.New(pool)
	h := NewServer(pool, slog.New(slog.NewTextHandler(io.Discard, nil)), "test").WithDeps(Deps{Store: store, Queue: queue.New(pool)}).Routes()
	at := time.Now().UTC().Add(-time.Minute)
	b := telemetry.Batch{Spans: []telemetry.Span{{TraceID: strings.Repeat("a", 32), SpanID: strings.Repeat("b", 16), Service: "checkout",
		Environment: "staging", Version: "1.4.2", Operation: "GET /", Kind: "server", StartTime: at, EndTime: at.Add(time.Millisecond), Status: "ok"}}}
	if err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
		_, err := storage.WriteBatch(context.Background(), tx, &b)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	get := func(path string) (int, string) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec.Code, rec.Body.String()
	}
	for path, want := range map[string]string{
		"/v1/services":                           `"environment":"staging"`,
		"/v1/traces?service=checkout@staging":    strings.Repeat("a", 32),
		"/v1/services/checkout@staging/versions": `"version":"1.4.2"`,
	} {
		if code, body := get(path); code != http.StatusOK || !strings.Contains(body, want) {
			t.Errorf("%s: %d %s, want %s", path, code, body, want)
		}
	}
	if code, _ := get("/v1/services/a%20b/versions"); code != http.StatusBadRequest {
		t.Errorf("bad name: %d", code)
	}
	if code, body := get("/v1/services/nobody/versions"); code != http.StatusOK || !strings.Contains(body, `"versions":[]`) {
		t.Errorf("unknown service: %d %s", code, body)
	}
}
