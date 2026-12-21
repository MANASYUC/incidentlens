package telemetry

import (
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

// Attribute keys used across the demo services.
const (
	AttrPeerService = "peer.service"
	AttrHTTPStatus  = "http.response.status_code"
)

// SpanExporter adapts OpenTelemetry's SDK to the IncidentLens contract.
// The OTel SDK does the hard parts (IDs, context propagation, timing);
// this only converts finished spans and hands them to a Shipper.
type SpanExporter struct {
	service string
	shipper *Shipper
}

var _ sdktrace.SpanExporter = (*SpanExporter)(nil)

// NewSpanExporter returns an exporter that labels spans with service.
func NewSpanExporter(service string, shipper *Shipper) *SpanExporter {
	return &SpanExporter{service: service, shipper: shipper}
}

// ExportSpans implements sdktrace.SpanExporter.
func (e *SpanExporter) ExportSpans(_ context.Context, spans []sdktrace.ReadOnlySpan) error {
	out := make([]Span, 0, len(spans))
	for _, s := range spans {
		out = append(out, convertSpan(e.service, s))
	}
	e.shipper.AddSpans(out...)
	return nil
}

// Shutdown implements sdktrace.SpanExporter. The Shipper is closed by its owner.
func (e *SpanExporter) Shutdown(context.Context) error { return nil }

func convertSpan(service string, s sdktrace.ReadOnlySpan) Span {
	sc := s.SpanContext()
	out := Span{
		TraceID:   sc.TraceID().String(),
		SpanID:    sc.SpanID().String(),
		Service:   service,
		Operation: truncate(s.Name(), 256),
		Kind:      kindOf(s.SpanKind()),
		StartTime: s.StartTime().UTC(),
		EndTime:   s.EndTime().UTC(),
		Status:    StatusOK,
	}
	if p := s.Parent(); p.IsValid() {
		out.ParentSpanID = p.SpanID().String()
	}
	if s.Status().Code == codes.Error {
		out.Status = StatusError
	}
	attrs := map[string]string{}
	for _, kv := range s.Attributes() {
		switch kv.Key {
		case AttrPeerService:
			out.PeerService = kv.Value.AsString()
		case AttrHTTPStatus:
			out.HTTPStatus = int(kv.Value.AsInt64())
		default:
			if len(attrs) < MaxAttributes {
				attrs[string(kv.Key)] = truncate(kv.Value.Emit(), MaxStringLen)
			}
		}
	}
	// otelhttp marks server spans as errors only for 5xx; mirror that rule
	// so error rate means "the service failed", not "the client was wrong".
	if out.Kind == KindServer && out.HTTPStatus >= 500 {
		out.Status = StatusError
	}
	if len(attrs) > 0 {
		out.Attributes = attrs
	}
	return out
}

func kindOf(k trace.SpanKind) string {
	switch k {
	case trace.SpanKindServer:
		return KindServer
	case trace.SpanKindClient:
		return KindClient
	default:
		return KindInternal
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// LogHandler is a slog.Handler that writes to an inner handler (e.g. JSON on
// stdout) and also ships each record, stamped with the active trace and span
// IDs from ctx. That stamp is what correlates logs with traces.
type LogHandler struct {
	inner   slog.Handler
	service string
	shipper *Shipper
	attrs   []slog.Attr
}

// NewLogHandler wraps inner.
func NewLogHandler(inner slog.Handler, service string, shipper *Shipper) *LogHandler {
	return &LogHandler{inner: inner, service: service, shipper: shipper}
}

func (h *LogHandler) Enabled(ctx context.Context, l slog.Level) bool { return h.inner.Enabled(ctx, l) }

func (h *LogHandler) Handle(ctx context.Context, r slog.Record) error {
	sc := trace.SpanContextFromContext(ctx)
	if sc.IsValid() {
		r.AddAttrs(slog.String("trace_id", sc.TraceID().String()), slog.String("span_id", sc.SpanID().String()))
	}
	if h.shipper != nil {
		l := Log{
			EventID:   uuid.NewString(),
			Timestamp: r.Time.UTC(),
			Service:   h.service,
			Level:     levelName(r.Level),
			Message:   truncate(r.Message, MaxStringLen),
		}
		if l.Timestamp.IsZero() {
			l.Timestamp = time.Now().UTC()
		}
		if sc.IsValid() {
			l.TraceID, l.SpanID = sc.TraceID().String(), sc.SpanID().String()
		}
		attrs := map[string]string{}
		add := func(a slog.Attr) bool {
			if a.Key != "trace_id" && a.Key != "span_id" && len(attrs) < MaxAttributes {
				attrs[a.Key] = truncate(a.Value.String(), MaxStringLen)
			}
			return true
		}
		for _, a := range h.attrs {
			add(a)
		}
		r.Attrs(add)
		if len(attrs) > 0 {
			l.Attributes = attrs
		}
		h.shipper.AddLog(l)
	}
	return h.inner.Handle(ctx, r)
}

func (h *LogHandler) WithAttrs(as []slog.Attr) slog.Handler {
	return &LogHandler{inner: h.inner.WithAttrs(as), service: h.service, shipper: h.shipper,
		attrs: append(append([]slog.Attr(nil), h.attrs...), as...)}
}

func (h *LogHandler) WithGroup(name string) slog.Handler {
	return &LogHandler{inner: h.inner.WithGroup(name), service: h.service, shipper: h.shipper, attrs: h.attrs}
}

func levelName(l slog.Level) string {
	switch {
	case l >= slog.LevelError:
		return "error"
	case l >= slog.LevelWarn:
		return "warn"
	case l >= slog.LevelInfo:
		return "info"
	default:
		return "debug"
	}
}

// PeerService returns the attribute that names a called service on a client span.
func PeerService(name string) attribute.KeyValue { return attribute.String(AttrPeerService, name) }

// HTTPStatus returns the status-code attribute in the form the exporter reads.
func HTTPStatus(code int) attribute.KeyValue { return attribute.Int(AttrHTTPStatus, code) }
