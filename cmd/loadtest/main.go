// Command loadtest measures one IncidentLens installation at one offered
// rate: how fast it accepts OTLP, how long until the data is queryable, and
// how the dashboard's queries behave meanwhile.
//
// It is open-loop: requests are sent on a fixed schedule whether or not
// earlier ones have finished, so a slow server shows up as latency and
// backlog instead of quietly lowering the load. See benchmarks/README.md.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"

	collogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	coltrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
)

// Result is one run. Counts are records (spans plus logs), not requests.
type Result struct {
	Label           string             `json:"label"`
	StartedAt       time.Time          `json:"started_at"`
	OfferedPerSec   float64            `json:"offered_per_sec"`
	DurationSec     float64            `json:"duration_sec"`
	BatchRecords    int                `json:"batch_records"`
	Sent            int                `json:"sent"`
	Accepted        int                `json:"accepted"`
	Rejected        int                `json:"rejected"` // 503: the queue pushed back
	Failed          int                `json:"failed"`
	Resent          int                `json:"resent"` // sent a second time on purpose
	Stored          int                `json:"stored"`
	PersistedPerSec float64            `json:"persisted_per_sec"`
	AcceptMs        Percentiles        `json:"accept_ms"`
	PersistMs       Percentiles        `json:"persist_ms"`
	MaxPendingJobs  int                `json:"max_pending_jobs"`
	MaxQueueAgeSec  float64            `json:"max_queue_age_sec"`
	DrainSec        float64            `json:"drain_sec"`
	QueryP95Ms      map[string]float64 `json:"query_p95_ms"`
}

// Percentiles of a set of durations in milliseconds.
type Percentiles struct {
	P50 float64 `json:"p50"`
	P95 float64 `json:"p95"`
	Max float64 `json:"max"`
}

const (
	spansPerTrace = 5
	logsPerTrace  = 2
	resendEvery   = 50 // one request in 50 is sent twice, as a retrying exporter would
)

func main() {
	var (
		otlp     = flag.String("otlp", "http://localhost:4318", "OTLP/HTTP base URL")
		api      = flag.String("api", "http://localhost:8080", "query API base URL")
		db       = flag.String("db", os.Getenv("DATABASE_URL"), "database URL, for counting what was stored")
		ingest   = flag.String("ingest-token", os.Getenv("INGEST_TOKEN"), "ingest token")
		view     = flag.String("dashboard-token", os.Getenv("DASHBOARD_TOKEN"), "dashboard token")
		rate     = flag.Float64("rate", 100, "records per second to offer")
		duration = flag.Duration("duration", time.Minute, "measured time")
		warmup   = flag.Duration("warmup", 5*time.Second, "unmeasured time at the same rate first")
		batch    = flag.Int("batch", 140, "records per trace+log export pair (rounded to whole traces)")
		label    = flag.String("label", "", "name for this run")
		out      = flag.String("out", "", "append the result as a JSON line to this file")
	)
	flag.Parse()
	r, err := run(context.Background(), target{*otlp, *api, *db, *ingest, *view}, *rate, *duration, *warmup, *batch)
	if err != nil {
		log.Fatal(err)
	}
	r.Label = *label
	line, _ := json.Marshal(r)
	if *out != "" {
		f, err := os.OpenFile(*out, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644) //nolint:gosec // a results file that is committed
		if err != nil {
			log.Fatal(err)
		}
		fmt.Fprintln(f, string(line))
		if err := f.Close(); err != nil {
			log.Fatal(err)
		}
	}
	fmt.Printf("| %s | %.0f | %.0f | %.1f | %.0f | %d | %.1f | %d / %d | %.0f |\n", r.Label, r.OfferedPerSec, r.PersistedPerSec,
		r.AcceptMs.P95, r.PersistMs.P95, r.MaxPendingJobs, r.DrainSec, r.Rejected, r.Failed, r.QueryP95Ms["traces"])
	if lost := r.Accepted - r.Stored; lost != 0 {
		log.Fatalf("accepted %d records but stored %d", r.Accepted, r.Stored)
	}
}

type target struct{ otlp, api, db, ingest, view string }

type sample struct {
	at       time.Time
	took     time.Duration
	status   int // 0 for a network error
	records  int
	repeated bool
}

func run(ctx context.Context, t target, rate float64, duration, warmup time.Duration, batch int) (*Result, error) {
	conn, err := pgx.Connect(ctx, t.db)
	if err != nil {
		return nil, fmt.Errorf("database: %w", err)
	}
	defer conn.Close(ctx)

	traces := max(batch/(spansPerTrace+logsPerTrace), 1)
	perPair := traces * (spansPerTrace + logsPerTrace)
	interval := time.Duration(float64(perPair) / rate * float64(time.Second))
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{MaxIdleConnsPerHost: 256}}

	var (
		mu      sync.Mutex
		samples []sample
		wg      sync.WaitGroup
	)
	send := func(path string, body []byte, records int, repeated bool) {
		start := time.Now()
		status := post(client, t.otlp+path, t.ingest, body)
		mu.Lock()
		defer mu.Unlock()
		samples = append(samples, sample{start, time.Since(start), status, records, repeated})
	}

	begin := time.Now()
	measureFrom, end := begin.Add(warmup), begin.Add(warmup+duration)
	pollCtx, stopPolling := context.WithCancel(ctx)
	defer stopPolling()
	poll := newPoller(t, measureFrom)
	pollDone := make(chan struct{})
	go func() { defer close(pollDone); poll.run(pollCtx) }()

	// The trace ID starts with the run's start time, so a run can count
	// exactly its own rows.
	run := uint64(begin.UnixNano())
	for n := 0; ; n++ {
		at := begin.Add(time.Duration(n) * interval)
		if !at.Before(end) {
			break
		}
		time.Sleep(time.Until(at))
		wg.Go(func() {
			spans, logs := export(run, n, traces)
			send("/v1/traces", spans, traces*spansPerTrace, false)
			send("/v1/logs", logs, traces*logsPerTrace, false)
			if n%resendEvery == 0 {
				send("/v1/traces", spans, traces*spansPerTrace, true)
			}
		})
	}
	wg.Wait()
	sent := time.Now()

	// Drain: wait until nothing is queued.
	for {
		var left int
		if err := conn.QueryRow(ctx, `SELECT count(*) FROM telemetry_jobs WHERE state IN ('pending', 'running')`).Scan(&left); err != nil {
			return nil, err
		}
		if left == 0 {
			break
		}
		if time.Since(sent) > 10*time.Minute {
			return nil, fmt.Errorf("%d jobs still queued 10 minutes after the last request", left)
		}
		time.Sleep(100 * time.Millisecond)
	}
	drained := time.Now()
	stopPolling()
	<-pollDone

	r := &Result{StartedAt: begin.UTC(), OfferedPerSec: rate, DurationSec: duration.Seconds(), BatchRecords: perPair,
		DrainSec: drained.Sub(sent).Seconds(), MaxPendingJobs: poll.maxPending, MaxQueueAgeSec: poll.maxAge, QueryP95Ms: map[string]float64{}}
	var accept []float64
	for _, s := range samples {
		if s.repeated {
			r.Resent += s.records
			continue
		}
		r.Sent += s.records
		switch s.status {
		case http.StatusOK:
			r.Accepted += s.records
		case http.StatusServiceUnavailable:
			r.Rejected += s.records
		default:
			r.Failed += s.records
		}
		if s.at.After(measureFrom) && s.status == http.StatusOK {
			accept = append(accept, float64(s.took.Microseconds())/1000)
		}
	}
	r.AcceptMs = percentiles(accept)
	for name, ms := range poll.queries {
		r.QueryP95Ms[name] = percentiles(ms).P95
	}
	prefix := fmt.Sprintf("%016x", run)
	if err := conn.QueryRow(ctx, `
		SELECT (SELECT count(*) FROM spans WHERE start_time >= $1::timestamptz - interval '1 minute' AND starts_with(trace_id, $2))
		     + (SELECT count(*) FROM logs WHERE recorded_at >= $1::timestamptz - interval '1 minute' AND starts_with(trace_id, $2))`,
		begin, prefix).Scan(&r.Stored); err != nil {
		return nil, err
	}
	// From the job's INSERT to just before its commit made the rows visible.
	if err := conn.QueryRow(ctx, `
		SELECT coalesce(percentile_cont(0.5) WITHIN GROUP (ORDER BY ms), 0), coalesce(percentile_cont(0.95) WITHIN GROUP (ORDER BY ms), 0), coalesce(max(ms), 0)
		FROM (SELECT extract(epoch FROM completed_at - created_at) * 1000 AS ms FROM telemetry_jobs
		      WHERE state = 'done' AND created_at >= $1 AND created_at <= $2) d`, measureFrom, sent).
		Scan(&r.PersistMs.P50, &r.PersistMs.P95, &r.PersistMs.Max); err != nil {
		return nil, err
	}
	r.PersistedPerSec = float64(r.Stored) / drained.Sub(begin).Seconds()
	return r, nil
}

func post(c *http.Client, url, token string, body []byte) int {
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return 0
	}
	req.Header.Set("Content-Type", "application/x-protobuf")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := c.Do(req)
	if err != nil {
		return 0
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
}

// poller does what one open dashboard does, a little faster: each second it
// requests the overview, the trace list and the queue state.
type poller struct {
	t           target
	measureFrom time.Time
	maxPending  int
	maxAge      float64
	queries     map[string][]float64
}

func newPoller(t target, from time.Time) *poller {
	return &poller{t: t, measureFrom: from, queries: map[string][]float64{}}
}

func (p *poller) run(ctx context.Context) {
	client := &http.Client{Timeout: 30 * time.Second}
	paths := map[string]string{"services": "/v1/services?minutes=15", "graph": "/v1/services/graph?minutes=15",
		"traces": "/v1/traces?minutes=15", "metrics": "/v1/metrics?minutes=15"}
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		if body, _, err := p.get(ctx, client, "/v1/ingestion"); err == nil {
			var s struct {
				Pending int      `json:"pending"`
				Age     *float64 `json:"oldest_pending_age_seconds"`
			}
			_ = json.Unmarshal(body, &s)
			p.maxPending = max(p.maxPending, s.Pending)
			if s.Age != nil {
				p.maxAge = max(p.maxAge, *s.Age)
			}
		}
		for name, path := range paths {
			_, took, err := p.get(ctx, client, path)
			if err == nil && time.Now().After(p.measureFrom) {
				p.queries[name] = append(p.queries[name], float64(took.Microseconds())/1000)
			} else if err != nil && ctx.Err() == nil {
				log.Printf("query %s: %v", name, err)
			}
		}
	}
}

func (p *poller) get(ctx context.Context, c *http.Client, path string) ([]byte, time.Duration, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.t.api+path, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+p.t.view)
	start := time.Now()
	resp, err := c.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err == nil && resp.StatusCode != http.StatusOK {
		err = fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return body, time.Since(start), err
}

func percentiles(v []float64) Percentiles {
	if len(v) == 0 {
		return Percentiles{}
	}
	sort.Float64s(v)
	at := func(q float64) float64 { return v[min(int(q*float64(len(v))), len(v)-1)] }
	return Percentiles{P50: at(0.5), P95: at(0.95), Max: v[len(v)-1]}
}

// export builds one trace export and the matching log export. Each trace is
// a checkout: checkout calls inventory and payment, 2% of payments fail.
func export(run uint64, n, traces int) (spanBody, logBody []byte) {
	spans := map[string][]*tracepb.Span{}
	var logs []*logspb.LogRecord
	now := time.Now()
	for i := range traces {
		tid := fmt.Appendf(nil, "%016x%08x%08x", run, n, i)
		trace := unhex(tid)
		seq := n*traces + i
		id := func(k int) []byte { return unhex(fmt.Appendf(nil, "%08x%07x%x", uint32(n), i, k+1)) }
		failed := seq%50 == 0
		add := func(service, name string, kind tracepb.Span_SpanKind, k, parent int, ms float64) {
			s := &tracepb.Span{TraceId: trace, SpanId: id(k), Name: name, Kind: kind,
				StartTimeUnixNano: uint64(now.Add(-time.Duration(ms * float64(time.Millisecond))).UnixNano()), EndTimeUnixNano: uint64(now.UnixNano()),
				Attributes: []*commonpb.KeyValue{str("http.route", name), str("app.release", "2026.12")}, Status: &tracepb.Status{}}
			if parent >= 0 {
				s.ParentSpanId = id(parent)
			}
			if failed && service != "bench-inventory" {
				s.Status.Code = tracepb.Status_STATUS_CODE_ERROR
			}
			spans[service] = append(spans[service], s)
		}
		ms := 20 + float64(seq%100)
		add("bench-checkout", "POST /checkout", tracepb.Span_SPAN_KIND_SERVER, 0, -1, ms*2)
		add("bench-checkout", "GET inventory", tracepb.Span_SPAN_KIND_CLIENT, 1, 0, ms/2)
		add("bench-inventory", "GET /stock", tracepb.Span_SPAN_KIND_SERVER, 2, 1, ms/3)
		add("bench-checkout", "POST payment", tracepb.Span_SPAN_KIND_CLIENT, 3, 0, ms)
		add("bench-payment", "POST /authorize", tracepb.Span_SPAN_KIND_SERVER, 4, 3, ms*0.9)
		for k := range logsPerTrace {
			logs = append(logs, &logspb.LogRecord{TraceId: trace, SpanId: id(0), TimeUnixNano: uint64(now.UnixNano()) + uint64(k),
				SeverityNumber: logspb.SeverityNumber_SEVERITY_NUMBER_INFO, SeverityText: "INFO",
				Body:       &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: fmt.Sprintf("checkout step %d finished", k)}},
				Attributes: []*commonpb.KeyValue{str("order.id", string(tid[16:]))}})
		}
	}
	tr := &coltrace.ExportTraceServiceRequest{}
	for service, list := range spans {
		tr.ResourceSpans = append(tr.ResourceSpans, &tracepb.ResourceSpans{Resource: resource(service), ScopeSpans: []*tracepb.ScopeSpans{{Spans: list}}})
	}
	spanBody, _ = proto.Marshal(tr)
	logBody, _ = proto.Marshal(&collogs.ExportLogsServiceRequest{ResourceLogs: []*logspb.ResourceLogs{
		{Resource: resource("bench-checkout"), ScopeLogs: []*logspb.ScopeLogs{{LogRecords: logs}}}}})
	return spanBody, logBody
}

func resource(service string) *resourcepb.Resource {
	return &resourcepb.Resource{Attributes: []*commonpb.KeyValue{str("service.name", service)}}
}

func str(k, v string) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}}}
}

func unhex(b []byte) []byte {
	out := make([]byte, len(b)/2)
	if _, err := fmt.Sscanf(string(b), "%x", &out); err != nil {
		panic(err)
	}
	return out
}
