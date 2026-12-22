// Package otlp accepts OpenTelemetry's standard wire format (OTLP over HTTP,
// protobuf or JSON) and converts it to the IncidentLens telemetry model.
// Any OpenTelemetry SDK or Collector can then send data to IncidentLens by
// pointing OTEL_EXPORTER_OTLP_ENDPOINT at it.
package otlp

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	collogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	coltrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	common "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	resource "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/MANASYUC/incidentlens/internal/telemetry"
)

// Rejected counts items dropped during conversion, with a reason each.
// OTLP's partial-success response reports these back to the sender.
type Rejected struct {
	Count   int64
	Reasons []string
}

func (r *Rejected) add(format string, args ...any) {
	r.Count++
	if len(r.Reasons) < 5 {
		r.Reasons = append(r.Reasons, fmt.Sprintf(format, args...))
	}
}

// validItem checks one converted item against the batch schema, so a single
// bad span is rejected through partial_success instead of failing the
// whole export with 400.
func validItem(b telemetry.Batch) error {
	b.SchemaVersion, b.BatchID = telemetry.SchemaVersion, "item"
	err := b.Validate()
	var ve *telemetry.ValidationError
	if errors.As(err, &ve) && len(ve.Problems) > 0 {
		return errors.New(ve.Problems[0])
	}
	return err
}

// Message joins the first reasons for the partial-success error_message.
func (r *Rejected) Message() string { return strings.Join(r.Reasons, "; ") }

// ConvertTraces maps an OTLP trace export to IncidentLens spans.
func ConvertTraces(req *coltrace.ExportTraceServiceRequest) ([]telemetry.Span, Rejected) {
	var out []telemetry.Span
	var rej Rejected
	for _, rs := range req.GetResourceSpans() {
		service := serviceName(rs.GetResource())
		for _, ss := range rs.GetScopeSpans() {
			for _, s := range ss.GetSpans() {
				sp, err := convertSpan(service, s)
				if err == nil {
					err = validItem(telemetry.Batch{Spans: []telemetry.Span{sp}})
				}
				if err != nil {
					rej.add("span %x: %v", s.GetSpanId(), err)
					continue
				}
				out = append(out, sp)
			}
		}
	}
	return out, rej
}

func convertSpan(service string, s *tracepb.Span) (telemetry.Span, error) {
	if len(s.GetTraceId()) != 16 || len(s.GetSpanId()) != 8 {
		return telemetry.Span{}, fmt.Errorf("trace_id must be 16 bytes and span_id 8 bytes")
	}
	sp := telemetry.Span{
		TraceID:   hex.EncodeToString(s.GetTraceId()),
		SpanID:    hex.EncodeToString(s.GetSpanId()),
		Service:   service,
		Operation: truncate(s.GetName(), 256),
		Kind:      kind(s.GetKind()),
		StartTime: time.Unix(0, int64(s.GetStartTimeUnixNano())).UTC(),
		EndTime:   time.Unix(0, int64(s.GetEndTimeUnixNano())).UTC(),
		Status:    telemetry.StatusOK,
	}
	if sp.Operation == "" {
		sp.Operation = "unnamed"
	}
	if len(s.GetParentSpanId()) == 8 {
		sp.ParentSpanID = hex.EncodeToString(s.GetParentSpanId())
	}
	if s.GetStatus().GetCode() == tracepb.Status_STATUS_CODE_ERROR {
		sp.Status = telemetry.StatusError
	}

	attrs := map[string]string{}
	var dbSystem, serverAddr string
	for _, kv := range s.GetAttributes() {
		v := valueString(kv.GetValue())
		switch kv.GetKey() {
		case "peer.service":
			sp.PeerService = serviceSlug(v)
		case "http.response.status_code", "http.status_code":
			if n, err := strconv.Atoi(v); err == nil {
				sp.HTTPStatus = n
			}
		case "db.system", "db.system.name":
			dbSystem = v
		case "server.address", "net.peer.name":
			serverAddr = v
		}
		if len(attrs) < telemetry.MaxAttributes {
			attrs[truncate(kv.GetKey(), 128)] = truncate(v, telemetry.MaxStringLen)
		}
	}
	// Without peer.service, name the callee from standard semantic
	// conventions so the service map still gets an edge.
	if sp.PeerService == "" && sp.Kind == telemetry.KindClient {
		switch {
		case dbSystem != "":
			sp.PeerService = serviceSlug(dbSystem)
		case serverAddr != "":
			sp.PeerService = serviceSlug(serverAddr)
		}
	}
	// Same rule as the native exporter: a server span with a 5xx is an error.
	if sp.Kind == telemetry.KindServer && sp.HTTPStatus >= 500 {
		sp.Status = telemetry.StatusError
	}
	if len(attrs) > 0 {
		sp.Attributes = attrs
	}
	return sp, nil
}

// ConvertLogs maps an OTLP logs export to IncidentLens logs.
func ConvertLogs(req *collogs.ExportLogsServiceRequest) ([]telemetry.Log, Rejected) {
	var out []telemetry.Log
	var rej Rejected
	for _, rl := range req.GetResourceLogs() {
		service := serviceName(rl.GetResource())
		for _, sl := range rl.GetScopeLogs() {
			for _, r := range sl.GetLogRecords() {
				l, err := convertLog(service, r)
				if err == nil {
					err = validItem(telemetry.Batch{Logs: []telemetry.Log{l}})
				}
				if err != nil {
					rej.add("log record: %v", err)
					continue
				}
				out = append(out, l)
			}
		}
	}
	return out, rej
}

func convertLog(service string, r *logspb.LogRecord) (telemetry.Log, error) {
	ts := r.GetTimeUnixNano()
	if ts == 0 {
		ts = r.GetObservedTimeUnixNano()
	}
	if ts == 0 {
		return telemetry.Log{}, fmt.Errorf("no timestamp")
	}
	msg := valueString(r.GetBody())
	if msg == "" {
		msg = "(empty)"
	}
	l := telemetry.Log{
		Timestamp: time.Unix(0, int64(ts)).UTC(),
		Service:   service,
		Level:     level(r.GetSeverityNumber(), r.GetSeverityText()),
		Message:   truncate(msg, telemetry.MaxStringLen),
	}
	if len(r.GetTraceId()) == 16 {
		l.TraceID = hex.EncodeToString(r.GetTraceId())
	}
	if len(r.GetSpanId()) == 8 {
		l.SpanID = hex.EncodeToString(r.GetSpanId())
	}
	attrs := map[string]string{}
	for _, kv := range r.GetAttributes() {
		if len(attrs) < telemetry.MaxAttributes {
			attrs[truncate(kv.GetKey(), 128)] = truncate(valueString(kv.GetValue()), telemetry.MaxStringLen)
		}
	}
	if len(attrs) > 0 {
		l.Attributes = attrs
	}
	// OTLP logs have no ID. Derive one from the record's content so a
	// retried export deduplicates instead of storing the log twice.
	h := sha256.New()
	fmt.Fprintf(h, "%s|%d|%s|%s|%s|%s", service, ts, l.TraceID, l.SpanID, l.Level, msg)
	// Sorted keys: Go map order is random, and the ID must be the same
	// every time the same record is sent, however it is batched.
	for _, k := range slices.Sorted(maps.Keys(attrs)) {
		fmt.Fprintf(h, "|%s=%s", k, attrs[k])
	}
	l.EventID = "otlp-" + hex.EncodeToString(h.Sum(nil))[:32]
	return l, nil
}

// serviceName reads the standard service.name resource attribute.
func serviceName(r *resource.Resource) string {
	for _, kv := range r.GetAttributes() {
		if kv.GetKey() == "service.name" {
			if s := serviceSlug(valueString(kv.GetValue())); s != "" {
				return s
			}
		}
	}
	return "unknown-service"
}

// serviceSlug turns any name into the lowercase form IncidentLens accepts
// (a-z, 0-9, '_', '.', '-'; at most 63 characters).
func serviceSlug(s string) string {
	var b strings.Builder
	for _, c := range strings.ToLower(strings.TrimSpace(s)) {
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '_', c == '.', c == '-':
			b.WriteRune(c)
		case c == ' ' || c == '/' || c == ':':
			b.WriteRune('-')
		}
		if b.Len() >= 63 {
			break
		}
	}
	out := strings.TrimLeft(b.String(), "_.-")
	if len(out) > 63 {
		out = out[:63]
	}
	return out
}

func kind(k tracepb.Span_SpanKind) string {
	switch k {
	case tracepb.Span_SPAN_KIND_SERVER, tracepb.Span_SPAN_KIND_CONSUMER:
		return telemetry.KindServer
	case tracepb.Span_SPAN_KIND_CLIENT, tracepb.Span_SPAN_KIND_PRODUCER:
		return telemetry.KindClient
	default:
		return telemetry.KindInternal
	}
}

func level(n logspb.SeverityNumber, text string) string {
	switch {
	case n >= logspb.SeverityNumber_SEVERITY_NUMBER_ERROR:
		return "error"
	case n >= logspb.SeverityNumber_SEVERITY_NUMBER_WARN:
		return "warn"
	case n >= logspb.SeverityNumber_SEVERITY_NUMBER_INFO:
		return "info"
	case n > 0:
		return "debug"
	}
	switch strings.ToLower(text) {
	case "error", "fatal", "critical":
		return "error"
	case "warn", "warning":
		return "warn"
	case "debug", "trace":
		return "debug"
	}
	return "info"
}

func valueString(v *common.AnyValue) string {
	switch x := v.GetValue().(type) {
	case *common.AnyValue_StringValue:
		return x.StringValue
	case *common.AnyValue_IntValue:
		return strconv.FormatInt(x.IntValue, 10)
	case *common.AnyValue_DoubleValue:
		return strconv.FormatFloat(x.DoubleValue, 'g', -1, 64)
	case *common.AnyValue_BoolValue:
		return strconv.FormatBool(x.BoolValue)
	case *common.AnyValue_BytesValue:
		return hex.EncodeToString(x.BytesValue)
	case *common.AnyValue_ArrayValue:
		parts := make([]string, 0, len(x.ArrayValue.GetValues()))
		for _, e := range x.ArrayValue.GetValues() {
			parts = append(parts, valueString(e))
		}
		return "[" + strings.Join(parts, ",") + "]"
	case *common.AnyValue_KvlistValue:
		parts := make([]string, 0, len(x.KvlistValue.GetValues()))
		for _, kv := range x.KvlistValue.GetValues() {
			parts = append(parts, kv.GetKey()+"="+valueString(kv.GetValue()))
		}
		return "{" + strings.Join(parts, ",") + "}"
	}
	return ""
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
