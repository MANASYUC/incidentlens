// Package telemetry defines the IncidentLens telemetry batch contract (v1)
// and helpers that produce it: an OpenTelemetry span exporter and a slog
// handler that ship spans and logs to the ingestion API.
//
// The contract is the project's own JSON format, not OTLP. See
// docs/decisions/0002-telemetry-format.md.
package telemetry

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

// SchemaVersion is the only batch version the ingestion API accepts today.
const SchemaVersion = 1

// Limits enforced by Validate. They keep one batch bounded in size and work.
const (
	MaxItemsPerBatch = 2000
	MaxStringLen     = 2048
	MaxAttributes    = 32
	MaxVersionLen    = 64
	MaxExceptions    = 8        // per span
	MaxStackLen      = 8 * 1024 // bytes of one stack trace
)

// Span kinds. Only "server" spans count as inbound requests in metrics.
const (
	KindServer   = "server"
	KindClient   = "client"
	KindInternal = "internal"
)

// Span statuses.
const (
	StatusOK    = "ok"
	StatusError = "error"
)

// Batch is the body of POST /v1/telemetry/batches.
type Batch struct {
	SchemaVersion int    `json:"schema_version"`
	BatchID       string `json:"batch_id"`
	Spans         []Span `json:"spans,omitempty"`
	Logs          []Log  `json:"logs,omitempty"`
}

// Span is one timed operation in a trace.
type Span struct {
	TraceID      string    `json:"trace_id"`
	SpanID       string    `json:"span_id"`
	ParentSpanID string    `json:"parent_span_id,omitempty"`
	Service      string    `json:"service"`
	Operation    string    `json:"operation"`
	Kind         string    `json:"kind"`
	StartTime    time.Time `json:"start_time"`
	EndTime      time.Time `json:"end_time"`
	Status       string    `json:"status"`
	HTTPStatus   int       `json:"http_status,omitempty"`
	// PeerService names the service a client span called, when known.
	// The service map uses it together with parent/child links.
	PeerService string            `json:"peer_service,omitempty"`
	Attributes  map[string]string `json:"attributes,omitempty"`
	// StatusMessage says why the span failed, when its author wrote that down.
	StatusMessage string `json:"status_message,omitempty"`
	// Exceptions are the errors the code recorded while the span ran.
	Exceptions []Exception `json:"exceptions,omitempty"`
	// Version and Environment say which build of the service this was, and
	// where it ran: "1.4.2" and "staging". See ServiceKey.
	Version     string `json:"version,omitempty"`
	Environment string `json:"environment,omitempty"`
}

// Exception is one error that the code recorded. A type or a message is
// required.
type Exception struct {
	Type       string    `json:"type,omitempty"`
	Message    string    `json:"message,omitempty"`
	Stacktrace string    `json:"stacktrace,omitempty"`
	Time       time.Time `json:"time,omitzero"`
}

// Log is one structured application event.
type Log struct {
	EventID    string            `json:"event_id"`
	Timestamp  time.Time         `json:"timestamp"`
	Service    string            `json:"service"`
	Level      string            `json:"level"`
	Message    string            `json:"message"`
	TraceID    string            `json:"trace_id,omitempty"`
	SpanID     string            `json:"span_id,omitempty"`
	Attributes map[string]string `json:"attributes,omitempty"`
	// Exception is the error this log reports, if it reports one.
	Exception   *Exception `json:"exception,omitempty"`
	Environment string     `json:"environment,omitempty"`
}

var (
	traceIDRe = regexp.MustCompile(`^[0-9a-f]{32}$`)
	spanIDRe  = regexp.MustCompile(`^[0-9a-f]{16}$`)
	nameRe    = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,62}$`)
	levels    = map[string]bool{"debug": true, "info": true, "warn": true, "error": true}
	kinds     = map[string]bool{KindServer: true, KindClient: true, KindInternal: true}
	statuses  = map[string]bool{StatusOK: true, StatusError: true}
)

// ValidationError lists every problem found in a batch, so a client can fix
// them all at once instead of one per request.
type ValidationError struct {
	Problems []string
}

func (e *ValidationError) Error() string {
	return fmt.Sprintf("invalid batch: %d problem(s), first: %s", len(e.Problems), e.Problems[0])
}

// Validate checks the envelope and each item. It returns *ValidationError.
func (b *Batch) Validate() error {
	var p []string
	add := func(format string, args ...any) {
		if len(p) < 50 { // cap the error list too
			p = append(p, fmt.Sprintf(format, args...))
		}
	}

	if b.SchemaVersion != SchemaVersion {
		add("schema_version must be %d", SchemaVersion)
	}
	if b.BatchID == "" || len(b.BatchID) > 64 {
		add("batch_id is required and at most 64 characters")
	}
	if hasNUL(b.BatchID) {
		add("batch_id contains a NUL character")
	}
	n := len(b.Spans) + len(b.Logs)
	if n == 0 {
		add("batch has no spans or logs")
	}
	if n > MaxItemsPerBatch {
		add("batch has %d items, max is %d", n, MaxItemsPerBatch)
	}

	for i, s := range b.Spans {
		if !traceIDRe.MatchString(s.TraceID) {
			add("spans[%d].trace_id must be 32 lowercase hex characters", i)
		}
		if !spanIDRe.MatchString(s.SpanID) {
			add("spans[%d].span_id must be 16 lowercase hex characters", i)
		}
		if s.ParentSpanID != "" && !spanIDRe.MatchString(s.ParentSpanID) {
			add("spans[%d].parent_span_id must be 16 lowercase hex characters", i)
		}
		if !nameRe.MatchString(s.Service) {
			add("spans[%d].service is invalid", i)
		}
		if s.PeerService != "" && !nameRe.MatchString(s.PeerService) {
			add("spans[%d].peer_service is invalid", i)
		}
		if s.Operation == "" || len(s.Operation) > 256 {
			add("spans[%d].operation is required and at most 256 characters", i)
		}
		if hasNUL(s.Operation) {
			add("spans[%d].operation contains a NUL character", i)
		}
		if !kinds[s.Kind] {
			add("spans[%d].kind must be server, client or internal", i)
		}
		if !statuses[s.Status] {
			add("spans[%d].status must be ok or error", i)
		}
		if s.StartTime.IsZero() || s.EndTime.Before(s.StartTime) {
			add("spans[%d] needs start_time <= end_time", i)
		}
		if s.HTTPStatus != 0 && (s.HTTPStatus < 100 || s.HTTPStatus > 599) {
			add("spans[%d].http_status out of range", i)
		}
		checkAttrs(add, fmt.Sprintf("spans[%d]", i), s.Attributes)
		if s.Environment != "" && !envRe.MatchString(s.Environment) {
			add("spans[%d].environment is invalid", i)
		}
		if len(s.Version) > MaxVersionLen || hasNUL(s.Version) {
			add("spans[%d].version is at most %d characters, without NUL", i, MaxVersionLen)
		}
		if len(s.StatusMessage) > MaxStringLen || hasNUL(s.StatusMessage) {
			add("spans[%d].status_message is at most %d characters, without NUL", i, MaxStringLen)
		}
		if len(s.Exceptions) > MaxExceptions {
			add("spans[%d] has %d exceptions, max is %d", i, len(s.Exceptions), MaxExceptions)
		}
		for _, x := range s.Exceptions {
			checkException(add, fmt.Sprintf("spans[%d]", i), x)
		}
	}

	for i, l := range b.Logs {
		if l.EventID == "" || len(l.EventID) > 64 {
			add("logs[%d].event_id is required and at most 64 characters", i)
		}
		if l.Timestamp.IsZero() {
			add("logs[%d].timestamp is required", i)
		}
		if !nameRe.MatchString(l.Service) {
			add("logs[%d].service is invalid", i)
		}
		if !levels[l.Level] {
			add("logs[%d].level must be debug, info, warn or error", i)
		}
		if l.Message == "" || len(l.Message) > MaxStringLen {
			add("logs[%d].message is required and at most %d characters", i, MaxStringLen)
		}
		if hasNUL(l.EventID) || hasNUL(l.Message) {
			add("logs[%d] event_id or message contains a NUL character", i)
		}
		if l.TraceID != "" && !traceIDRe.MatchString(l.TraceID) {
			add("logs[%d].trace_id must be 32 lowercase hex characters", i)
		}
		if l.SpanID != "" && !spanIDRe.MatchString(l.SpanID) {
			add("logs[%d].span_id must be 16 lowercase hex characters", i)
		}
		checkAttrs(add, fmt.Sprintf("logs[%d]", i), l.Attributes)
		if l.Environment != "" && !envRe.MatchString(l.Environment) {
			add("logs[%d].environment is invalid", i)
		}
		if l.Exception != nil {
			checkException(add, fmt.Sprintf("logs[%d]", i), *l.Exception)
		}
	}

	if len(p) > 0 {
		return &ValidationError{Problems: p}
	}
	return nil
}

// hasNUL reports whether s contains U+0000, which PostgreSQL text and jsonb
// cannot store. Rejecting it here gives the producer a 422, not a retryable 503.
func hasNUL(s string) bool { return strings.ContainsRune(s, 0) }

func checkException(add func(string, ...any), where string, x Exception) {
	switch {
	case x.Type == "" && x.Message == "":
		add("%s has an exception that needs a type or a message", where)
	case len(x.Type) > 256 || len(x.Message) > MaxStringLen || len(x.Stacktrace) > MaxStackLen:
		add("%s has an exception that is too long: type up to 256, message up to %d, stacktrace up to %d characters", where, MaxStringLen, MaxStackLen)
	case hasNUL(x.Type) || hasNUL(x.Message) || hasNUL(x.Stacktrace):
		add("%s has an exception with a NUL character", where)
	}
}

func checkAttrs(add func(string, ...any), where string, attrs map[string]string) {
	if len(attrs) > MaxAttributes {
		add("%s has %d attributes, max is %d", where, len(attrs), MaxAttributes)
	}
	for k, v := range attrs {
		if len(k) > 128 || len(v) > MaxStringLen {
			add("%s attribute %q is too long", where, k)
			return
		}
		if hasNUL(k) || hasNUL(v) {
			add("%s attribute %q contains a NUL character", where, k)
			return
		}
	}
}
