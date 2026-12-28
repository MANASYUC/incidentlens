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
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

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
		from := readOrigin(rs.GetResource())
		for _, ss := range rs.GetScopeSpans() {
			for _, s := range ss.GetSpans() {
				sp, err := convertSpan(from, s)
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

func convertSpan(from origin, s *tracepb.Span) (telemetry.Span, error) {
	if len(s.GetTraceId()) != 16 || len(s.GetSpanId()) != 8 {
		return telemetry.Span{}, fmt.Errorf("trace_id must be 16 bytes and span_id 8 bytes")
	}
	sp := telemetry.Span{
		TraceID:   hex.EncodeToString(s.GetTraceId()),
		SpanID:    hex.EncodeToString(s.GetSpanId()),
		Service:   from.service,
		Operation: truncate(s.GetName(), 256),
		Kind:      kind(s.GetKind()),
		StartTime: nanos(s.GetStartTimeUnixNano()),
		EndTime:   nanos(s.GetEndTimeUnixNano()),
		Status:    telemetry.StatusOK,

		Version:     from.version,
		Environment: from.environment,
	}
	if sp.Operation == "" {
		sp.Operation = "unnamed"
	}
	if len(s.GetParentSpanId()) == 8 {
		sp.ParentSpanID = hex.EncodeToString(s.GetParentSpanId())
	}
	if s.GetStatus().GetCode() == tracepb.Status_STATUS_CODE_ERROR {
		sp.Status = telemetry.StatusError
		sp.StatusMessage = truncate(s.GetStatus().GetMessage(), telemetry.MaxStringLen)
	}
	for _, ev := range s.GetEvents() {
		if ev.GetName() != "exception" || len(sp.Exceptions) == telemetry.MaxExceptions {
			continue
		}
		if x := exception(ev.GetAttributes()); x != nil {
			x.Time = nanos(ev.GetTimeUnixNano())
			sp.Exceptions = append(sp.Exceptions, *x)
		}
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
		from := readOrigin(rl.GetResource())
		for _, sl := range rl.GetScopeLogs() {
			for _, r := range sl.GetLogRecords() {
				l, err := convertLog(from, r)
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

func convertLog(from origin, r *logspb.LogRecord) (telemetry.Log, error) {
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
		Timestamp:   nanos(ts),
		Service:     from.service,
		Environment: from.environment,
		Level:       level(r.GetSeverityNumber(), r.GetSeverityText()),
		Message:     truncate(msg, telemetry.MaxStringLen),
	}
	if len(r.GetTraceId()) == 16 {
		l.TraceID = hex.EncodeToString(r.GetTraceId())
	}
	if len(r.GetSpanId()) == 8 {
		l.SpanID = hex.EncodeToString(r.GetSpanId())
	}
	l.Exception = exception(r.GetAttributes())
	attrs := map[string]string{}
	for _, kv := range r.GetAttributes() {
		if l.Exception != nil && strings.HasPrefix(kv.GetKey(), "exception.") {
			continue // kept in l.Exception
		}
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
	fmt.Fprintf(h, "%s|%d|%s|%s|%s|%s", telemetry.ServiceKey(from.service, from.environment), ts, l.TraceID, l.SpanID, l.Level, msg)
	// Sorted keys: Go map order is random, and the ID must be the same
	// every time the same record is sent, however it is batched.
	for _, k := range slices.Sorted(maps.Keys(attrs)) {
		fmt.Fprintf(h, "|%s=%s", k, attrs[k])
	}
	if x := l.Exception; x != nil {
		fmt.Fprintf(h, "|%s|%s|%s", x.Type, x.Message, x.Stacktrace)
	}
	l.EventID = "otlp-" + hex.EncodeToString(h.Sum(nil))[:32]
	return l, nil
}

// exception reads the standard exception.* attributes. OpenTelemetry puts them
// on a span event named "exception", or in newer versions on a log record. It
// returns nil when there is neither a type nor a message.
func exception(attrs []*common.KeyValue) *telemetry.Exception {
	var x telemetry.Exception
	for _, kv := range attrs {
		switch v := valueString(kv.GetValue()); kv.GetKey() {
		case "exception.type":
			x.Type = truncate(v, 256)
		case "exception.message":
			x.Message = truncate(v, telemetry.MaxStringLen)
		case "exception.stacktrace":
			x.Stacktrace = shorten(v, telemetry.MaxStackLen)
		}
	}
	if x.Type == "" && x.Message == "" {
		return nil
	}
	return &x
}

// origin is who sent the telemetry, from the resource attributes.
type origin struct{ service, version, environment string }

func readOrigin(r *resource.Resource) origin {
	o := origin{service: "unknown-service"}
	var oldName string
	for _, kv := range r.GetAttributes() {
		switch v := valueString(kv.GetValue()); kv.GetKey() {
		case "service.name":
			if s := serviceSlug(v); s != "" {
				o.service = s
			}
		case "service.version":
			o.version = truncate(strings.TrimSpace(v), telemetry.MaxVersionLen)
		case "deployment.environment.name":
			o.environment = truncate(serviceSlug(v), 32)
		case "deployment.environment": // the name before OpenTelemetry renamed it
			oldName = truncate(serviceSlug(v), 32)
		}
	}
	if o.environment == "" {
		o.environment = oldName
	}
	return o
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

// nanos reads an OTLP timestamp. One beyond the year 2262 does not fit and
// becomes that year, instead of wrapping around to 1677.
func nanos(ns uint64) time.Time {
	return time.Unix(0, int64(min(ns, math.MaxInt64))).UTC()
}

// truncate cuts s to at most n bytes, never inside a character.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// shorten cuts the middle out of s, so that at most n bytes are left. Some
// languages write the error at the top of a stack trace and others at the
// bottom, so both ends are worth keeping.
func shorten(s string, n int) string {
	if len(s) <= n {
		return s
	}
	half := max(n-40, 0) / 2 // 40 leaves room for the note in the middle
	head, tail := truncate(s, half), s[len(s)-half:]
	for tail != "" && !utf8.RuneStart(tail[0]) {
		tail = tail[1:]
	}
	return fmt.Sprintf("%s\n... %d bytes left out ...\n%s", head, len(s)-len(head)-len(tail), tail)
}
