package telemetry

import (
	"context"
	"log/slog"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// Attribute keys used across the demo services. Both are standard
// OpenTelemetry semantic conventions, so any OTLP sender can set them.
const (
	AttrPeerService = "peer.service"
	AttrHTTPStatus  = "http.response.status_code"
)

// PeerService returns the attribute that names a called service on a client span.
func PeerService(name string) attribute.KeyValue { return attribute.String(AttrPeerService, name) }

// HTTPStatus returns the standard HTTP status-code attribute.
func HTTPStatus(code int) attribute.KeyValue { return attribute.Int(AttrHTTPStatus, code) }

// TraceIDHandler wraps a slog.Handler and stamps trace_id and span_id from
// the active span onto every record, so local log lines can be matched with
// traces by eye or by grep.
type TraceIDHandler struct{ slog.Handler }

// Handle implements slog.Handler.
func (h TraceIDHandler) Handle(ctx context.Context, r slog.Record) error {
	if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
		r.AddAttrs(slog.String("trace_id", sc.TraceID().String()), slog.String("span_id", sc.SpanID().String()))
	}
	return h.Handler.Handle(ctx, r)
}

// WithAttrs implements slog.Handler.
func (h TraceIDHandler) WithAttrs(as []slog.Attr) slog.Handler {
	return TraceIDHandler{h.Handler.WithAttrs(as)}
}

// WithGroup implements slog.Handler.
func (h TraceIDHandler) WithGroup(name string) slog.Handler {
	return TraceIDHandler{h.Handler.WithGroup(name)}
}
