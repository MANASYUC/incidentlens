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

	"go.opentelemetry.io/contrib/bridges/otelslog"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	"go.opentelemetry.io/otel/sdk/resource"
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

	tracing  *versions
	shutdown []func(context.Context) error
	mux      *http.ServeMux
}

// Fail logs an error and records it on the active span, with a stack trace,
// the way error-reporting middleware does.
func (rt *Runtime) Fail(ctx context.Context, msg string, err error, args ...any) {
	span := trace.SpanFromContext(ctx)
	span.RecordError(err, trace.WithStackTrace(true))
	span.SetStatus(codes.Error, err.Error())
	rt.Logger.ErrorContext(ctx, msg, append(args, "err", err)...)
}

// Route registers an application handler. otelhttp wraps it so every
// request gets a server span named after the route pattern and continues
// the caller's trace from the incoming traceparent header.
func (rt *Runtime) Route(pattern string, h http.HandlerFunc) {
	rt.mux.Handle(pattern, otelhttp.NewHandler(h, pattern, otelhttp.WithTracerProvider(rt.tracing)))
}

// Env reads an environment variable with a default.
func Env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// Setup configures OpenTelemetry the standard way: spans and logs go out
// over OTLP/HTTP to OTEL_EXPORTER_OTLP_ENDPOINT, with any headers from
// OTEL_EXPORTER_OTLP_HEADERS (for example an Authorization token). The demo
// services therefore use IncidentLens exactly as any other app would.
func Setup(service string) *Runtime {
	ctx := context.Background()
	stdout := telemetry.TraceIDHandler{Handler: slog.NewJSONHandler(os.Stdout, nil)}
	rt := &Runtime{Service: service, Fault: NewFault(), mux: http.NewServeMux()}
	// The version and environment come from OTEL_RESOURCE_ATTRIBUTES.
	res, err := resource.New(ctx, resource.WithFromEnv(), resource.WithAttributes(attribute.String("service.name", service)))
	if err != nil {
		slog.New(stdout).Warn("OTEL_RESOURCE_ATTRIBUTES", "err", err)
	}

	var tpOpts []sdktrace.TracerProviderOption
	var handler slog.Handler = stdout
	if os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") != "" {
		// Both exporters read the endpoint and headers from the environment.
		if exp, err := otlptracehttp.New(ctx); err == nil {
			tpOpts = append(tpOpts, sdktrace.WithBatcher(exp, sdktrace.WithBatchTimeout(time.Second)))
		} else {
			slog.New(stdout).Error("trace exporter", "err", err)
		}
		if exp, err := otlploghttp.New(ctx); err == nil {
			lp := sdklog.NewLoggerProvider(
				sdklog.WithResource(res),
				sdklog.WithProcessor(sdklog.NewBatchProcessor(exp, sdklog.WithExportInterval(time.Second))),
			)
			rt.shutdown = append(rt.shutdown, lp.Shutdown)
			// Every record goes to stdout and, via the OTel bridge (which
			// attaches the active trace and span IDs), to IncidentLens.
			handler = slog.NewMultiHandler(stdout, otelslog.NewHandler(service, otelslog.WithLoggerProvider(lp)))
		} else {
			slog.New(stdout).Error("log exporter", "err", err)
		}
	}
	rt.setTracing(res, tpOpts...)
	rt.shutdown = append([]func(context.Context) error{rt.tracing.Shutdown}, rt.shutdown...)
	otel.SetTracerProvider(rt.tracing)
	// W3C traceparent headers carry the trace ID from service to service.
	otel.SetTextMapPropagator(propagation.TraceContext{})

	rt.Logger = slog.New(handler).With("service", service)
	if os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") == "" {
		rt.Logger.Warn("OTEL_EXPORTER_OTLP_ENDPOINT not set; telemetry is logged locally only")
	}
	return rt
}

// Serve runs the registered routes on addr, plus /healthz and the guarded
// /admin/fault controls (both untraced), until SIGINT/SIGTERM.
func (rt *Runtime) Serve(addr string) error {
	mux := rt.mux
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		WriteJSON(w, http.StatusOK, map[string]any{"status": "ok", "service": rt.Service})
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
	// Flush spans first, then logs, so nothing buffered is lost on a clean stop.
	var errs []error
	for _, f := range rt.shutdown {
		errs = append(errs, f(shutdownCtx))
	}
	return errors.Join(errs...)
}
