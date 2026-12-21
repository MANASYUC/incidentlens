// Package demo holds the shared plumbing for the demo checkout application:
// tracing and log setup, the bounded fault injector, and traced HTTP calls.
// The demo is a test harness. It uses fabricated users, products and payments.
package demo

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"github.com/MANASYUC/incidentlens/internal/telemetry"
)

// Runtime is what every demo service gets at startup.
type Runtime struct {
	Service string
	Logger  *slog.Logger
	Tracer  trace.Tracer
	Fault   *Fault

	shipper  *telemetry.Shipper
	provider *sdktrace.TracerProvider
	mux      *http.ServeMux
}

// Route registers an application handler. otelhttp wraps it so every
// request gets a server span named after the route pattern and continues
// the caller's trace from the incoming traceparent header.
func (rt *Runtime) Route(pattern string, h http.HandlerFunc) {
	rt.mux.Handle(pattern, otelhttp.NewHandler(h, pattern))
}

// Env reads an environment variable with a default.
func Env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// Setup configures OpenTelemetry tracing with W3C trace-context propagation,
// a slog logger that ships correlated logs, and the fault injector.
func Setup(service string) *Runtime {
	stdout := slog.NewJSONHandler(os.Stdout, nil)

	var shipper *telemetry.Shipper
	if url := os.Getenv("INGEST_URL"); url != "" {
		shipper = telemetry.NewShipper(telemetry.ShipperConfig{
			Endpoint: url,
			Token:    os.Getenv("INGEST_TOKEN"),
		})
	}

	opts := []sdktrace.TracerProviderOption{
		sdktrace.WithSampler(sdktrace.AlwaysSample()),
	}
	if shipper != nil {
		opts = append(opts, sdktrace.WithBatcher(
			telemetry.NewSpanExporter(service, shipper),
			sdktrace.WithBatchTimeout(time.Second),
		))
	}
	tp := sdktrace.NewTracerProvider(opts...)
	otel.SetTracerProvider(tp)
	// W3C traceparent headers carry the trace ID from service to service.
	otel.SetTextMapPropagator(propagation.TraceContext{})

	var handler slog.Handler = stdout
	if shipper != nil {
		handler = telemetry.NewLogHandler(stdout, service, shipper)
	}
	logger := slog.New(handler).With("service", service)
	if shipper == nil {
		logger.Warn("INGEST_URL not set; telemetry is logged locally only")
	}

	return &Runtime{
		Service:  service,
		Logger:   logger,
		Tracer:   tp.Tracer("incidentlens/demo/" + service),
		Fault:    NewFault(),
		shipper:  shipper,
		provider: tp,
		mux:      http.NewServeMux(),
	}
}

// Serve runs the registered routes on addr, plus /healthz and the guarded
// /admin/fault controls (both untraced), until SIGINT/SIGTERM.
func (rt *Runtime) Serve(addr string) error {
	mux := rt.mux
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		WriteJSON(w, http.StatusOK, map[string]any{"status": "ok", "service": rt.Service, "telemetry": rt.TelemetryStats()})
	})
	mux.Handle("/admin/fault", RequireToken(Env("ADMIN_TOKEN", ""), rt.Fault.Handler(rt.Logger)))

	srv := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() {
		rt.Logger.Info("listening", "addr", addr)
		errCh <- srv.ListenAndServe()
	}()
	select {
	case err := <-errCh:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-ctx.Done():
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
	_ = rt.provider.Shutdown(shutdownCtx) // flushes spans into the shipper
	if rt.shipper != nil {
		return rt.shipper.Close(shutdownCtx)
	}
	return nil
}

// TelemetryStats reports how much telemetry was sent, dropped or failed.
func (rt *Runtime) TelemetryStats() telemetry.Stats {
	if rt.shipper == nil {
		return telemetry.Stats{}
	}
	return rt.shipper.Stats()
}
