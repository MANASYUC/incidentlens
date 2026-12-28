package otlp

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	sdkresource "go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	collogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	coltrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"

	"github.com/MANASYUC/incidentlens/internal/telemetry"
)

type fakeQueue struct {
	mu      sync.Mutex
	batches map[string]telemetry.Batch
}

func (f *fakeQueue) Enqueue(_ context.Context, id string, payload []byte, _ int) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, dup := f.batches[id]; dup {
		return false, nil
	}
	var b telemetry.Batch
	_ = json.Unmarshal(payload, &b)
	f.batches[id] = b
	return true, nil
}

func (f *fakeQueue) spans() []telemetry.Span {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []telemetry.Span
	for _, b := range f.batches {
		out = append(out, b.Spans...)
	}
	return out
}

func newServer(t *testing.T) (*fakeQueue, *httptest.Server) {
	q := &fakeQueue{batches: map[string]telemetry.Batch{}}
	mux := http.NewServeMux()
	(&Receiver{Queue: q, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}).Routes(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return q, srv
}

// TestRealSDKExporter sends spans with the official OpenTelemetry OTLP/HTTP
// exporter (protobuf, gzip), exactly as a third-party app would.
func TestRealSDKExporter(t *testing.T) {
	q, srv := newServer(t)
	exp, err := otlptracehttp.New(context.Background(),
		otlptracehttp.WithEndpointURL(srv.URL+"/v1/traces"),
		otlptracehttp.WithCompression(otlptracehttp.GzipCompression),
	)
	if err != nil {
		t.Fatal(err)
	}
	res := sdkresource.NewSchemaless(attribute.String("service.name", "Orders API"))
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exp), sdktrace.WithResource(res))
	tr := tp.Tracer("test")

	ctx, root := tr.Start(context.Background(), "GET /orders", trace.WithSpanKind(trace.SpanKindServer),
		trace.WithAttributes(attribute.Int("http.response.status_code", 503)))
	_, db := tr.Start(ctx, "SELECT orders", trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(attribute.String("db.system", "postgresql")))
	db.SetStatus(codes.Error, "timeout")
	db.End()
	root.End()
	if err := tp.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}

	spans := q.spans()
	if len(spans) != 2 {
		t.Fatalf("got %d spans, want 2", len(spans))
	}
	byOp := map[string]telemetry.Span{}
	for _, s := range spans {
		byOp[s.Operation] = s
	}
	r, d := byOp["GET /orders"], byOp["SELECT orders"]
	if r.Service != "orders-api" || r.Kind != "server" || r.HTTPStatus != 503 || r.Status != "error" {
		t.Errorf("root = %+v", r)
	}
	if d.ParentSpanID != r.SpanID || d.TraceID != r.TraceID {
		t.Error("db span is not linked to its parent")
	}
	if d.PeerService != "postgresql" || d.Status != "error" {
		t.Errorf("db = %+v", d)
	}
}

func TestJSONWithHexIDsAndLogs(t *testing.T) {
	q, srv := newServer(t)
	now := time.Now().UnixNano()
	body := `{"resourceLogs":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"billing"}}]},
	  "scopeLogs":[{"logRecords":[{"timeUnixNano":"` + itoa(now) + `","severityNumber":17,
	  "body":{"stringValue":"card declined"},"traceId":"5b8efff798038103d269b633813fc60c","spanId":"eee19b7ec3c1b174"}]}]}]}`

	post := func() *http.Response {
		resp, err := http.Post(srv.URL+"/v1/logs", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	if resp := post(); resp.StatusCode != 200 {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("status %d: %s", resp.StatusCode, b)
	}
	post() // an exporter retry: same body, same batch ID, stored once
	if len(q.batches) != 1 {
		t.Fatalf("batches = %d, want 1", len(q.batches))
	}
	for _, b := range q.batches {
		l := b.Logs[0]
		if l.Service != "billing" || l.Level != "error" || l.TraceID != "5b8efff798038103d269b633813fc60c" || l.SpanID != "eee19b7ec3c1b174" {
			t.Errorf("log = %+v", l)
		}
	}
}

func TestRejectsBadInput(t *testing.T) {
	_, srv := newServer(t)
	cases := []struct {
		name, ct, enc string
		body          []byte
		want          int
	}{
		{"wrong content type", "text/plain", "", []byte("x"), http.StatusUnsupportedMediaType},
		{"garbage protobuf", "application/x-protobuf", "", []byte{0xff, 0xff, 0xff}, http.StatusBadRequest},
		{"gzip bomb", "application/x-protobuf", "gzip", gzipZeros(MaxInflatedBytes + 1024), http.StatusRequestEntityTooLarge},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/traces", bytes.NewReader(c.body))
			req.Header.Set("Content-Type", c.ct)
			if c.enc != "" {
				req.Header.Set("Content-Encoding", c.enc)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != c.want {
				t.Errorf("status = %d, want %d", resp.StatusCode, c.want)
			}
		})
	}
}

func TestServiceSlug(t *testing.T) {
	for in, want := range map[string]string{"Orders API": "orders-api", "svc/v2:prod": "svc-v2-prod", "__x": "x", "Ünïcode": "ncode"} {
		if got := serviceSlug(in); got != want {
			t.Errorf("serviceSlug(%q) = %q, want %q", in, got, want)
		}
	}
}

func gzipZeros(n int) []byte {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	_, _ = gz.Write(make([]byte, n))
	_ = gz.Close()
	return buf.Bytes()
}

func itoa(n int64) string { b, _ := json.Marshal(n); return string(b) }

func TestOneBadSpanIsRejectedNotTheWholeExport(t *testing.T) {
	q, srv := newServer(t)
	now := time.Now().UnixNano()
	span := func(id string, start, end int64) string {
		return `{"traceId":"5b8efff798038103d269b633813fc60c","spanId":"` + id + `","name":"GET /x","kind":2,
		  "startTimeUnixNano":"` + itoa(start) + `","endTimeUnixNano":"` + itoa(end) + `"}`
	}
	body := `{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"web"}}]},
	  "scopeSpans":[{"spans":[` + span("eee19b7ec3c1b174", now, now+1e6) + `,` +
		span("eee19b7ec3c1b175", now, now-1e6) + `]}]}]}` // second one ends before it starts
	resp, err := http.Post(srv.URL+"/v1/traces", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d: %s", resp.StatusCode, b)
	}
	var out struct {
		PartialSuccess struct {
			RejectedSpans string `json:"rejectedSpans"`
			ErrorMessage  string `json:"errorMessage"`
		} `json:"partialSuccess"`
	}
	_ = json.Unmarshal(b, &out)
	if out.PartialSuccess.RejectedSpans != "1" || !strings.Contains(out.PartialSuccess.ErrorMessage, "end_time") {
		t.Errorf("partial success = %+v (body %s)", out.PartialSuccess, b)
	}
	if got := q.spans(); len(got) != 1 || got[0].SpanID != "eee19b7ec3c1b174" {
		t.Errorf("stored spans = %+v, want only the valid one", got)
	}
}

func TestLogEventIDIsStableWithManyAttributes(t *testing.T) {
	now := time.Now().UnixNano()
	body := `{"resourceLogs":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"billing"}}]},
	  "scopeLogs":[{"logRecords":[{"timeUnixNano":"` + itoa(now) + `","severityNumber":9,"body":{"stringValue":"paid"},
	  "attributes":[{"key":"a","value":{"stringValue":"1"}},{"key":"b","value":{"stringValue":"2"}},
	  {"key":"c","value":{"stringValue":"3"}},{"key":"d","value":{"stringValue":"4"}}]}]}]}]}`
	ids := map[string]bool{}
	for range 30 {
		req := &collogs.ExportLogsServiceRequest{}
		if err := unmarshal([]byte(body), true, req); err != nil {
			t.Fatal(err)
		}
		logs, _ := ConvertLogs(req)
		ids[logs[0].EventID] = true
	}
	if len(ids) != 1 {
		t.Fatalf("one record produced %d different event IDs", len(ids))
	}
}

// TestExceptionsAreKept uses the official SDK's RecordError, the call that
// most instrumentation libraries make when a request throws.
func TestExceptionsAreKept(t *testing.T) {
	q, srv := newServer(t)
	exp, err := otlptracehttp.New(context.Background(), otlptracehttp.WithEndpointURL(srv.URL+"/v1/traces"))
	if err != nil {
		t.Fatal(err)
	}
	res := sdkresource.NewSchemaless(attribute.String("service.name", "orders"))
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exp), sdktrace.WithResource(res))
	_, sp := tp.Tracer("test").Start(context.Background(), "GET /orders", trace.WithSpanKind(trace.SpanKindServer))
	sp.AddEvent("cache miss") // an ordinary event is not an exception
	sp.RecordError(&http.ProtocolError{ErrorString: "bad gateway"}, trace.WithStackTrace(true))
	sp.SetStatus(codes.Error, "upstream answered with nonsense")
	sp.End()
	if err := tp.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}

	got := q.spans()[0]
	if got.StatusMessage != "upstream answered with nonsense" {
		t.Errorf("status message = %q", got.StatusMessage)
	}
	if len(got.Exceptions) != 1 {
		t.Fatalf("exceptions = %+v, want 1", got.Exceptions)
	}
	x := got.Exceptions[0]
	if x.Type != "*http.ProtocolError" || x.Message != "bad gateway" || x.Time.IsZero() {
		t.Errorf("exception = %+v", x)
	}
	if !strings.Contains(x.Stacktrace, "TestExceptionsAreKept") {
		t.Errorf("stack trace does not name this function:\n%s", x.Stacktrace)
	}
}

// Newer instrumentation reports an exception as a log record instead of a
// span event. Both arrive as exceptions.
func TestExceptionOnALogRecord(t *testing.T) {
	stack := "Traceback (most recent call last):\n" + strings.Repeat("  File \"app.py\", line 1\n", 2000) + "ValueError: no such order"
	body := `{"resourceLogs":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"billing"}}]},
	  "scopeLogs":[{"logRecords":[{"timeUnixNano":"1766000000000000000","severityNumber":17,"body":{"stringValue":"request failed"},
	  "attributes":[{"key":"exception.type","value":{"stringValue":"ValueError"}},{"key":"exception.message","value":{"stringValue":"no such order"}},
	  {"key":"exception.stacktrace","value":{"stringValue":` + quote(stack) + `}},{"key":"order.id","value":{"intValue":"7"}}]}]}]}]}`
	req := &collogs.ExportLogsServiceRequest{}
	if err := unmarshal([]byte(body), true, req); err != nil {
		t.Fatal(err)
	}
	logs, rej := ConvertLogs(req)
	if len(logs) != 1 || rej.Count != 0 {
		t.Fatalf("logs = %d, rejected = %+v", len(logs), rej)
	}
	x := logs[0].Exception
	if x == nil || x.Type != "ValueError" || x.Message != "no such order" {
		t.Fatalf("exception = %+v", x)
	}
	// Python puts the error last and Java puts it first, so a long trace
	// must keep both ends.
	if len(x.Stacktrace) > telemetry.MaxStackLen || !strings.HasPrefix(x.Stacktrace, "Traceback") || !strings.HasSuffix(x.Stacktrace, "ValueError: no such order") {
		t.Errorf("stack trace (%d bytes) lost an end", len(x.Stacktrace))
	}
	if want := map[string]string{"order.id": "7"}; !maps.Equal(logs[0].Attributes, want) {
		t.Errorf("attributes = %v, want %v: the exception should not be stored twice", logs[0].Attributes, want)
	}
}

func quote(s string) string { b, _ := json.Marshal(s); return string(b) }

func TestShortenKeepsBothEndsAndWholeCharacters(t *testing.T) {
	for _, n := range []int{100, 101, 102, 103} {
		got := shorten(strings.Repeat("é", 500), n)
		if len(got) > n || !utf8.ValidString(got) || !strings.Contains(got, "left out") {
			t.Errorf("shorten to %d gave %d bytes, valid = %v: %q", n, len(got), utf8.ValidString(got), got)
		}
	}
	if got := shorten("short", 100); got != "short" {
		t.Errorf("shorten changed a short string to %q", got)
	}
}

// Which version sent a span, and from which environment, is on the resource.
func TestVersionAndEnvironment(t *testing.T) {
	for _, c := range []struct{ name, attrs, env, version string }{
		{"current name", `{"key":"deployment.environment.name","value":{"stringValue":"Staging"}},{"key":"service.version","value":{"stringValue":"1.4.2"}}`, "staging", "1.4.2"},
		{"older name", `{"key":"deployment.environment","value":{"stringValue":"QA 2"}}`, "qa-2", ""},
		{"both names", `{"key":"deployment.environment.name","value":{"stringValue":"new"}},{"key":"deployment.environment","value":{"stringValue":"old"}}`, "new", ""},
		{"neither", `{"key":"host.name","value":{"stringValue":"web-1"}}`, "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			resource := `"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"web"}},` + c.attrs + `]}`
			spans := &coltrace.ExportTraceServiceRequest{}
			if err := unmarshal([]byte(`{"resourceSpans":[{`+resource+`,"scopeSpans":[{"spans":[{"traceId":"5b8efff798038103d269b633813fc60c",
				"spanId":"eee19b7ec3c1b174","name":"GET /","kind":2,"startTimeUnixNano":"1766000000000000000","endTimeUnixNano":"1766000000001000000"}]}]}]}`), true, spans); err != nil {
				t.Fatal(err)
			}
			got, rej := ConvertTraces(spans)
			if len(got) != 1 {
				t.Fatalf("rejected: %+v", rej)
			}
			if got[0].Service != "web" || got[0].Environment != c.env || got[0].Version != c.version {
				t.Errorf("span from %q in %q, version %q; want web in %q, version %q", got[0].Service, got[0].Environment, got[0].Version, c.env, c.version)
			}
			logs := &collogs.ExportLogsServiceRequest{}
			if err := unmarshal([]byte(`{"resourceLogs":[{`+resource+`,"scopeLogs":[{"logRecords":[{"timeUnixNano":"1766000000000000000","body":{"stringValue":"hi"}}]}]}]}`), true, logs); err != nil {
				t.Fatal(err)
			}
			if l, _ := ConvertLogs(logs); l[0].Environment != c.env {
				t.Errorf("log environment = %q, want %q", l[0].Environment, c.env)
			}
		})
	}
}
