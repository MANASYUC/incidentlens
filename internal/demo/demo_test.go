package demo

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestFaultValidationAndExpiry(t *testing.T) {
	f := NewFault()
	if err := f.Set(FaultSpec{DelayMS: 6000}); err == nil {
		t.Fatal("expected delay above 5000ms to be rejected")
	}
	if err := f.Set(FaultSpec{ErrorRate: 1.5}); err == nil {
		t.Fatal("expected error_rate above 1 to be rejected")
	}

	now := time.Now()
	f.now = func() time.Time { return now }
	if err := f.Set(FaultSpec{ErrorRate: 1, TTLSeconds: 60}); err != nil {
		t.Fatal(err)
	}
	if !f.Current().Active || !f.ShouldFail() {
		t.Fatal("fault should be active")
	}
	now = now.Add(61 * time.Second)
	if f.Current().Active {
		t.Fatal("fault should have expired")
	}
}

func TestRequireToken(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})
	cases := []struct {
		token, header string
		want          int
	}{
		{"", "Bearer x", http.StatusNotFound}, // disabled when unset
		{"s3cret", "", http.StatusUnauthorized},
		{"s3cret", "Bearer wrong", http.StatusUnauthorized},
		{"s3cret", "Bearer s3cret", http.StatusOK},
	}
	for _, c := range cases {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		if c.header != "" {
			req.Header.Set("Authorization", c.header)
		}
		RequireToken(c.token, ok).ServeHTTP(rec, req)
		if rec.Code != c.want {
			t.Errorf("token=%q header=%q: got %d, want %d", c.token, c.header, rec.Code, c.want)
		}
	}
}

// TestCallPropagatesTrace checks the core tracing invariant: the callee sees
// the caller's trace ID, and its parent is the caller's client span.
func TestCallPropagatesTrace(t *testing.T) {
	exp := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exp))
	otel.SetTextMapPropagator(propagation.TraceContext{})
	rt := &Runtime{Service: "checkout", Tracer: tp.Tracer("test"), Fault: NewFault()}

	var gotTraceParent string
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotTraceParent = r.Header.Get("traceparent")
	}))
	defer peer.Close()

	ctx, root := rt.Tracer.Start(context.Background(), "root")
	if _, err := rt.Call(ctx, peer.Client(), "payment", http.MethodGet, peer.URL, time.Second, nil); err != nil {
		t.Fatal(err)
	}
	root.End()

	spans := exp.GetSpans()
	if len(spans) != 2 {
		t.Fatalf("got %d spans, want 2", len(spans))
	}
	client := spans[0]
	if client.Parent.SpanID() != root.SpanContext().SpanID() {
		t.Error("client span is not a child of root")
	}
	want := "00-" + root.SpanContext().TraceID().String() + "-" + client.SpanContext.SpanID().String() + "-01"
	if gotTraceParent != want {
		t.Errorf("traceparent = %q, want %q", gotTraceParent, want)
	}
}
