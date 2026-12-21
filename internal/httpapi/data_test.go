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
	"strings"
	"testing"
	"time"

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
