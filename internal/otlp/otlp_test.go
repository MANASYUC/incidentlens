package otlp

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	sdkresource "go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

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
