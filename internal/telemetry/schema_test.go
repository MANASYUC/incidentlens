package telemetry

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func validBatch() Batch {
	t0 := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	return Batch{
		SchemaVersion: 1,
		BatchID:       "b-1",
		Spans: []Span{{
			TraceID: strings.Repeat("a", 32), SpanID: strings.Repeat("b", 16),
			Service: "checkout", Operation: "POST /checkout", Kind: KindServer,
			StartTime: t0, EndTime: t0.Add(20 * time.Millisecond), Status: StatusOK, HTTPStatus: 200,
		}},
		Logs: []Log{{
			EventID: "e-1", Timestamp: t0, Service: "checkout", Level: "info", Message: "checkout completed",
			TraceID: strings.Repeat("a", 32),
		}},
	}
}

func TestValidateAcceptsValidBatch(t *testing.T) {
	b := validBatch()
	if err := b.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
}

func TestValidateRejects(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Batch)
		want   string
	}{
		{"wrong version", func(b *Batch) { b.SchemaVersion = 2 }, "schema_version"},
		{"missing batch id", func(b *Batch) { b.BatchID = "" }, "batch_id"},
		{"empty batch", func(b *Batch) { b.Spans, b.Logs = nil, nil }, "no spans or logs"},
		{"bad trace id", func(b *Batch) { b.Spans[0].TraceID = "XYZ" }, "trace_id"},
		{"end before start", func(b *Batch) { b.Spans[0].EndTime = b.Spans[0].StartTime.Add(-time.Second) }, "start_time"},
		{"bad kind", func(b *Batch) { b.Spans[0].Kind = "producer" }, "kind"},
		{"bad level", func(b *Batch) { b.Logs[0].Level = "fatal" }, "level"},
		{"bad environment", func(b *Batch) { b.Spans[0].Environment = "Live @ home" }, "environment"},
		{"bad log environment", func(b *Batch) { b.Logs[0].Environment = "a@b" }, "environment"},
		{"long version", func(b *Batch) { b.Spans[0].Version = strings.Repeat("1", MaxVersionLen+1) }, "version"},
		{"long status message", func(b *Batch) { b.Spans[0].StatusMessage = strings.Repeat("x", MaxStringLen+1) }, "status_message"},
		{"nameless exception", func(b *Batch) { b.Spans[0].Exceptions = []Exception{{Stacktrace: "at main"}} }, "needs a type or a message"},
		{"too many exceptions", func(b *Batch) { b.Spans[0].Exceptions = make([]Exception, MaxExceptions+1) }, "exceptions, max is"},
		{"long stack trace", func(b *Batch) {
			b.Logs[0].Exception = &Exception{Type: "E", Stacktrace: strings.Repeat("x", MaxStackLen+1)}
		}, "stacktrace"},
		{"NUL in exception", func(b *Batch) { b.Logs[0].Exception = &Exception{Type: "E", Message: "a\x00b"} }, "NUL"},
		{"too many items", func(b *Batch) { b.Logs = make([]Log, MaxItemsPerBatch+1) }, "max is"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := validBatch()
			tt.mutate(&b)
			err := b.Validate()
			var ve *ValidationError
			if !errors.As(err, &ve) {
				t.Fatalf("err = %v, want *ValidationError", err)
			}
			if !strings.Contains(strings.Join(ve.Problems, "; "), tt.want) {
				t.Errorf("problems %q do not mention %q", ve.Problems, tt.want)
			}
		})
	}
}
