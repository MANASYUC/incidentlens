package otlp

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"

	"google.golang.org/genproto/googleapis/rpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	collogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	coltrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"

	"github.com/MANASYUC/incidentlens/internal/queue"
	"github.com/MANASYUC/incidentlens/internal/telemetry"
)

// Size limits. Compressed bodies are capped, and so is what they inflate
// to, so a small gzip bomb cannot exhaust memory.
const (
	MaxBodyBytes     = 4 << 20
	MaxInflatedBytes = 16 << 20
)

// Enqueuer stores a batch durably (implemented by *queue.Queue).
type Enqueuer interface {
	Enqueue(ctx context.Context, batchID string, payload []byte, items int) (bool, error)
}

// Receiver serves OTLP/HTTP: POST /v1/traces and POST /v1/logs.
// Metrics (/v1/metrics) are not accepted yet; IncidentLens derives its
// metrics from spans.
type Receiver struct {
	Queue  Enqueuer
	Logger *slog.Logger
}

// Routes registers the OTLP endpoints on mux.
func (rc *Receiver) Routes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/traces", rc.handleTraces)
	mux.HandleFunc("POST /v1/logs", rc.handleLogs)
	mux.HandleFunc("POST /v1/metrics", func(w http.ResponseWriter, r *http.Request) {
		writeStatus(w, r, http.StatusNotImplemented, "IncidentLens derives metrics from spans; OTLP metrics are not accepted")
	})
}

func (rc *Receiver) handleTraces(w http.ResponseWriter, r *http.Request) {
	body, isJSON, ok := readBody(w, r)
	if !ok {
		return
	}
	req := &coltrace.ExportTraceServiceRequest{}
	if err := unmarshal(body, isJSON, req); err != nil {
		writeStatus(w, r, http.StatusBadRequest, "cannot decode ExportTraceServiceRequest: "+err.Error())
		return
	}
	spans, rej := ConvertTraces(req)
	var batches []telemetry.Batch
	for i := 0; i < len(spans); i += telemetry.MaxItemsPerBatch {
		batches = append(batches, telemetry.Batch{Spans: spans[i:min(i+telemetry.MaxItemsPerBatch, len(spans))]})
	}
	if !rc.enqueue(w, r, body, batches) {
		return
	}
	resp := &coltrace.ExportTraceServiceResponse{}
	if rej.Count > 0 {
		resp.PartialSuccess = &coltrace.ExportTracePartialSuccess{RejectedSpans: rej.Count, ErrorMessage: rej.Message()}
	}
	writeProto(w, r, http.StatusOK, resp)
}

func (rc *Receiver) handleLogs(w http.ResponseWriter, r *http.Request) {
	body, isJSON, ok := readBody(w, r)
	if !ok {
		return
	}
	req := &collogs.ExportLogsServiceRequest{}
	if err := unmarshal(body, isJSON, req); err != nil {
		writeStatus(w, r, http.StatusBadRequest, "cannot decode ExportLogsServiceRequest: "+err.Error())
		return
	}
	logs, rej := ConvertLogs(req)
	var batches []telemetry.Batch
	for i := 0; i < len(logs); i += telemetry.MaxItemsPerBatch {
		batches = append(batches, telemetry.Batch{Logs: logs[i:min(i+telemetry.MaxItemsPerBatch, len(logs))]})
	}
	if !rc.enqueue(w, r, body, batches) {
		return
	}
	resp := &collogs.ExportLogsServiceResponse{}
	if rej.Count > 0 {
		resp.PartialSuccess = &collogs.ExportLogsPartialSuccess{RejectedLogRecords: rej.Count, ErrorMessage: rej.Message()}
	}
	writeProto(w, r, http.StatusOK, resp)
}

// enqueue stores each batch as a durable job. Batch IDs come from a hash of
// the request body, so an exporter retrying the same request is deduplicated.
func (rc *Receiver) enqueue(w http.ResponseWriter, r *http.Request, body []byte, batches []telemetry.Batch) bool {
	sum := sha256.Sum256(body)
	prefix := "otlp-" + hex.EncodeToString(sum[:12])
	for i := range batches {
		b := &batches[i]
		b.SchemaVersion = telemetry.SchemaVersion
		b.BatchID = fmt.Sprintf("%s-%d", prefix, i)
		if err := b.Validate(); err != nil {
			var ve *telemetry.ValidationError
			if errors.As(err, &ve) {
				writeStatus(w, r, http.StatusBadRequest, "telemetry failed validation: "+ve.Problems[0])
				return false
			}
			writeStatus(w, r, http.StatusBadRequest, err.Error())
			return false
		}
		payload, _ := json.Marshal(b)
		if _, err := rc.Queue.Enqueue(r.Context(), b.BatchID, payload, len(b.Spans)+len(b.Logs)); err != nil {
			// 503 with Retry-After is retryable per the OTLP spec.
			w.Header().Set("Retry-After", "5")
			if !errors.Is(err, queue.ErrFull) {
				rc.Logger.Error("otlp enqueue failed", "err", err)
			}
			writeStatus(w, r, http.StatusServiceUnavailable, "ingestion temporarily unavailable; retry later")
			return false
		}
	}
	return true
}

func readBody(w http.ResponseWriter, r *http.Request) ([]byte, bool, bool) {
	ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	var isJSON bool
	switch ct {
	case "application/x-protobuf":
	case "application/json":
		isJSON = true
	default:
		writeStatus(w, r, http.StatusUnsupportedMediaType, "Content-Type must be application/x-protobuf or application/json")
		return nil, false, false
	}
	var rd io.Reader = http.MaxBytesReader(w, r.Body, MaxBodyBytes)
	switch r.Header.Get("Content-Encoding") {
	case "", "identity":
	case "gzip":
		gz, err := gzip.NewReader(rd)
		if err != nil {
			writeStatus(w, r, http.StatusBadRequest, "invalid gzip body")
			return nil, false, false
		}
		defer gz.Close()
		rd = gz
	default:
		writeStatus(w, r, http.StatusUnsupportedMediaType, "Content-Encoding must be gzip or identity")
		return nil, false, false
	}
	body, err := io.ReadAll(io.LimitReader(rd, MaxInflatedBytes+1))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeStatus(w, r, http.StatusRequestEntityTooLarge, "request body exceeds 4 MiB")
		} else {
			writeStatus(w, r, http.StatusBadRequest, "cannot read body: "+err.Error())
		}
		return nil, false, false
	}
	if len(body) > MaxInflatedBytes {
		writeStatus(w, r, http.StatusRequestEntityTooLarge, "decompressed body exceeds 16 MiB")
		return nil, false, false
	}
	return body, isJSON, true
}

func unmarshal(body []byte, isJSON bool, m proto.Message) error {
	if !isJSON {
		return proto.Unmarshal(body, m)
	}
	fixed, err := hexIDsToBase64(body)
	if err != nil {
		return err
	}
	return protojson.UnmarshalOptions{DiscardUnknown: true}.Unmarshal(fixed, m)
}

// hexIDsToBase64 rewrites traceId/spanId/parentSpanId values. The OTLP JSON
// encoding writes these as hex, but protojson expects base64 for bytes.
func hexIDsToBase64(body []byte) ([]byte, error) {
	var doc any
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, err
	}
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			for k, val := range x {
				if s, ok := val.(string); ok && (k == "traceId" || k == "spanId" || k == "parentSpanId") {
					if b, err := hex.DecodeString(s); err == nil {
						x[k] = base64.StdEncoding.EncodeToString(b)
					}
					continue
				}
				walk(val)
			}
		case []any:
			for _, e := range x {
				walk(e)
			}
		}
	}
	walk(doc)
	return json.Marshal(doc)
}

// writeProto answers in the encoding the client used.
func writeProto(w http.ResponseWriter, r *http.Request, code int, m proto.Message) {
	ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	var b []byte
	if ct == "application/json" {
		b, _ = protojson.Marshal(m)
		w.Header().Set("Content-Type", "application/json")
	} else {
		b, _ = proto.Marshal(m)
		w.Header().Set("Content-Type", "application/x-protobuf")
	}
	w.WriteHeader(code)
	_, _ = w.Write(b)
}

// writeStatus sends a google.rpc.Status, as the OTLP spec asks for errors.
func writeStatus(w http.ResponseWriter, r *http.Request, code int, msg string) {
	writeProto(w, r, code, &status.Status{Code: int32(code), Message: msg})
}
