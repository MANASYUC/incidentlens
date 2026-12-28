package demo

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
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

// A bad release has to look like one: the same service, reporting a new
// version for as long as the fault lasts.
func TestReleaseFaultChangesTheReportedVersion(t *testing.T) {
	exp := tracetest.NewInMemoryExporter()
	rt := &Runtime{Service: "payment", Fault: NewFault()}
	rt.setTracing(resource.NewSchemaless(attribute.String("service.name", "payment"), attribute.String("service.version", "1.0.0")), sdktrace.WithSyncer(exp))
	version := func() string {
		exp.Reset()
		_, sp := rt.Tracer.Start(context.Background(), "work")
		sp.End()
		v, _ := exp.GetSpans()[0].Resource.Set().Value("service.version")
		return v.AsString()
	}
	if got := version(); got != "1.0.0" {
		t.Errorf("before: %q", got)
	}
	if err := rt.Fault.Set(FaultSpec{Version: "1.1.0", ErrorRate: 0.3}); err != nil {
		t.Fatal(err)
	}
	if got := version(); got != "1.1.0" {
		t.Errorf("during: %q", got)
	}
	rt.Fault.Clear()
	if got := version(); got != "1.0.0" {
		t.Errorf("after: %q", got)
	}
	if err := rt.Fault.Set(FaultSpec{Version: "1.1.0\nx"}); err == nil {
		t.Error("a version with a line break was accepted")
	}
}

func TestFailRecordsTheErrorWithItsStack(t *testing.T) {
	exp := tracetest.NewInMemoryExporter()
	rt := &Runtime{Service: "payment", Fault: NewFault(), Logger: slog.New(slog.DiscardHandler)}
	rt.setTracing(resource.Empty(), sdktrace.WithSyncer(exp))
	ctx, sp := rt.Tracer.Start(context.Background(), "POST /authorize")
	rt.Fail(ctx, "payment failed", errors.New("provider is down"))
	sp.End()
	got := exp.GetSpans()[0]
	if got.Status.Description != "provider is down" || len(got.Events) != 1 || got.Events[0].Name != "exception" {
		t.Fatalf("span = %+v", got)
	}
	attrs := attribute.NewSet(got.Events[0].Attributes...)
	if stack, _ := attrs.Value("exception.stacktrace"); !strings.Contains(stack.AsString(), "TestFailRecordsTheErrorWithItsStack") {
		t.Errorf("stack trace = %q", stack.AsString())
	}
}
