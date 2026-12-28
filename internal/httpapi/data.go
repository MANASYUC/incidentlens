package httpapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/MANASYUC/incidentlens/internal/queue"
	"github.com/MANASYUC/incidentlens/internal/storage"
	"github.com/MANASYUC/incidentlens/internal/telemetry"
)

// Limits for the data endpoints.
const (
	MaxIngestBytes = 4 << 20 // 4 MiB per batch
	MaxRange       = 6 * time.Hour
	DefaultRange   = 15 * time.Minute
	DefaultLimit   = 50
	MaxLimit       = 200
)

// IngestResponse is returned with 202 Accepted.
type IngestResponse struct {
	BatchID   string `json:"batch_id"`
	Accepted  int    `json:"accepted_items"`
	Duplicate bool   `json:"duplicate"`
}

// handleIngest validates a batch and stores it as a durable job. 202 means
// "safely queued", not "processed": the response is sent only after the
// INSERT has committed, so a crash after 202 cannot lose the batch.
func (s *Server) handleIngest(w http.ResponseWriter, r *http.Request) {
	body := http.MaxBytesReader(w, r.Body, MaxIngestBytes)
	var b telemetry.Batch
	dec := json.NewDecoder(body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&b); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			WriteError(w, http.StatusRequestEntityTooLarge, "too_large", "batch exceeds 4 MiB")
			return
		}
		WriteError(w, http.StatusBadRequest, "invalid_json", "body is not a valid telemetry batch: "+err.Error())
		return
	}
	if err := b.Validate(); err != nil {
		var ve *telemetry.ValidationError
		if errors.As(err, &ve) {
			WriteError(w, http.StatusUnprocessableEntity, "invalid_batch", "batch failed validation", ve.Problems...)
			return
		}
		WriteError(w, http.StatusBadRequest, "invalid_batch", err.Error())
		return
	}

	payload, _ := json.Marshal(b) // normalized; unknown fields already rejected
	items := len(b.Spans) + len(b.Logs)
	inserted, err := s.deps.Queue.Enqueue(r.Context(), b.BatchID, payload, items)
	switch {
	case errors.Is(err, queue.ErrFull):
		w.Header().Set("Retry-After", "5")
		WriteError(w, http.StatusServiceUnavailable, "overloaded", "ingestion queue is full; retry later")
		return
	case err != nil:
		s.logger.Error("enqueue failed", "err", err, "batch_id", b.BatchID)
		w.Header().Set("Retry-After", "2")
		WriteError(w, http.StatusServiceUnavailable, "unavailable", "could not store batch; retry later")
		return
	}
	writeJSON(w, http.StatusAccepted, IngestResponse{BatchID: b.BatchID, Accepted: items, Duplicate: !inserted})
}

func (s *Server) handleIngestionStats(w http.ResponseWriter, r *http.Request) {
	st, err := s.deps.Queue.Stats(r.Context())
	if err != nil {
		s.internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// ServicesResponse is GET /v1/services.
type ServicesResponse struct {
	From     time.Time                `json:"from"`
	To       time.Time                `json:"to"`
	Services []storage.ServiceSummary `json:"services"`
	Rules    RulesResponse            `json:"rules"`
}

func (s *Server) handleServices(w http.ResponseWriter, r *http.Request) {
	from, to, ok := timeRange(w, r)
	if !ok {
		return
	}
	out, err := s.deps.Store.Services(r.Context(), from, to)
	if err != nil {
		s.internalError(w, err)
		return
	}
	for i := range out {
		out[i].MaxP95Ms = s.rules(out[i].Name).MaxP95Ms
	}
	writeJSON(w, http.StatusOK, ServicesResponse{from, to, out, s.rules("")})
}

// VersionsResponse is GET /v1/services/{service}/versions.
type VersionsResponse struct {
	Service  string            `json:"service"`
	Versions []storage.Version `json:"versions"`
}

func (s *Server) handleVersions(w http.ResponseWriter, r *http.Request) {
	svc := r.PathValue("service")
	if !telemetry.ValidServiceKey(svc) {
		WriteError(w, http.StatusBadRequest, "invalid_request", "invalid service name")
		return
	}
	out, err := s.deps.Store.Versions(r.Context(), svc)
	if err != nil {
		s.internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, VersionsResponse{svc, out})
}

// GraphResponse is GET /v1/services/graph.
type GraphResponse struct {
	From  time.Time      `json:"from"`
	To    time.Time      `json:"to"`
	Nodes []string       `json:"nodes"`
	Edges []storage.Edge `json:"edges"`
}

func (s *Server) handleGraph(w http.ResponseWriter, r *http.Request) {
	from, to, ok := timeRange(w, r)
	if !ok {
		return
	}
	edges, err := s.deps.Store.Graph(r.Context(), from, to)
	if err != nil {
		s.internalError(w, err)
		return
	}
	nodes := []string{}
	seen := map[string]bool{}
	for _, e := range edges {
		for _, n := range []string{e.From, e.To} {
			if !seen[n] {
				seen[n] = true
				nodes = append(nodes, n)
			}
		}
	}
	writeJSON(w, http.StatusOK, GraphResponse{from, to, nodes, edges})
}

// WindowsResponse is GET /v1/metrics.
type WindowsResponse struct {
	From          time.Time              `json:"from"`
	To            time.Time              `json:"to"`
	WindowSeconds float64                `json:"window_seconds"`
	Windows       []storage.MetricWindow `json:"windows"`
}

func (s *Server) handleWindows(w http.ResponseWriter, r *http.Request) {
	from, to, ok := timeRange(w, r)
	if !ok {
		return
	}
	svc := r.URL.Query().Get("service")
	if svc != "" && !telemetry.ValidServiceKey(svc) {
		WriteError(w, http.StatusBadRequest, "invalid_request", "invalid service name")
		return
	}
	out, err := s.deps.Store.Metrics(r.Context(), svc, from, to)
	if err != nil {
		s.internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, WindowsResponse{from, to, storage.WindowSize.Seconds(), out})
}

// TracesResponse is GET /v1/traces. NextCursor asks for the next page, and
// is null on the last one.
type TracesResponse struct {
	Traces     []storage.TraceSummary `json:"traces"`
	NextCursor *string                `json:"next_cursor"`
}

func (s *Server) handleTraces(w http.ResponseWriter, r *http.Request) {
	from, to, ok := timeRange(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	f := storage.TraceFilter{From: from, To: to, Service: q.Get("service"), ErrorsOnly: q.Get("status") == "error"}
	if f.Service != "" && !telemetry.ValidServiceKey(f.Service) {
		WriteError(w, http.StatusBadRequest, "invalid_request", "invalid service name")
		return
	}
	if v := q.Get("min_duration_ms"); v != "" {
		d, err := strconv.ParseFloat(v, 64)
		if err != nil || d < 0 {
			WriteError(w, http.StatusBadRequest, "invalid_request", "min_duration_ms must be a non-negative number")
			return
		}
		f.MinDurationMs = d
	}
	if f.Limit, ok = limit(w, r); !ok {
		return
	}
	if f.Before, ok = cursor(w, r); !ok {
		return
	}
	out, err := s.deps.Store.Traces(r.Context(), f)
	if err != nil {
		s.internalError(w, err)
		return
	}
	resp := TracesResponse{Traces: out}
	if len(out) == f.Limit {
		resp.NextCursor = encodeCursor(out[len(out)-1].StartTime, out[len(out)-1].TraceID)
	}
	writeJSON(w, http.StatusOK, resp)
}

var traceIDRe = regexp.MustCompile(`^[0-9a-f]{32}$`)

func (s *Server) handleTrace(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("traceID")
	if !traceIDRe.MatchString(id) {
		WriteError(w, http.StatusBadRequest, "invalid_request", "trace ID must be 32 lowercase hex characters")
		return
	}
	t, err := s.deps.Store.TraceByID(r.Context(), id)
	if err != nil {
		s.internalError(w, err)
		return
	}
	if t == nil {
		WriteError(w, http.StatusNotFound, "not_found", "trace not found")
		return
	}
	writeJSON(w, http.StatusOK, t)
}

// LogsResponse is GET /v1/logs.
type LogsResponse struct {
	Logs       []storage.LogRow `json:"logs"`
	NextCursor *string          `json:"next_cursor"`
}

func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request) {
	from, to, ok := timeRange(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	f := storage.LogFilter{From: from, To: to, Service: q.Get("service"), Level: q.Get("level"),
		TraceID: q.Get("trace_id"), Query: q.Get("q")}
	switch {
	case f.Service != "" && !telemetry.ValidServiceKey(f.Service):
		WriteError(w, http.StatusBadRequest, "invalid_request", "invalid service name")
		return
	case f.Level != "" && f.Level != "debug" && f.Level != "info" && f.Level != "warn" && f.Level != "error":
		WriteError(w, http.StatusBadRequest, "invalid_request", "level must be debug, info, warn or error")
		return
	case f.TraceID != "" && !traceIDRe.MatchString(f.TraceID):
		WriteError(w, http.StatusBadRequest, "invalid_request", "invalid trace_id")
		return
	case len(f.Query) > 200:
		WriteError(w, http.StatusBadRequest, "invalid_request", "q is at most 200 characters")
		return
	}
	if f.Limit, ok = limit(w, r); !ok {
		return
	}
	if f.Before, ok = cursor(w, r); !ok {
		return
	}
	out, err := s.deps.Store.Logs(r.Context(), f)
	if err != nil {
		s.internalError(w, err)
		return
	}
	resp := LogsResponse{Logs: out}
	if len(out) == f.Limit {
		resp.NextCursor = encodeCursor(out[len(out)-1].RecordedAt, out[len(out)-1].EventID)
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) internalError(w http.ResponseWriter, err error) {
	if errors.Is(err, context.Canceled) {
		// The caller went away (the dashboard cancels a poll it no longer
		// needs), so nobody reads this and nothing is wrong.
		WriteError(w, 499, "canceled", "request canceled")
		return
	}
	s.logger.Error("request failed", "err", err, "request_id", w.Header().Get("X-Request-ID"))
	WriteError(w, http.StatusInternalServerError, "internal", "internal error")
}

// timeRange reads from/to (RFC 3339) or minutes=N. Default: the last 15
// minutes. The range is capped so one request cannot scan everything.
func timeRange(w http.ResponseWriter, r *http.Request) (time.Time, time.Time, bool) {
	q := r.URL.Query()
	to := time.Now().UTC()
	from := to.Add(-DefaultRange)
	if v := q.Get("minutes"); v != "" {
		m, err := strconv.Atoi(v)
		if err != nil || m <= 0 || time.Duration(m)*time.Minute > MaxRange {
			WriteError(w, http.StatusBadRequest, "invalid_request", "minutes must be between 1 and 360")
			return from, to, false
		}
		from = to.Add(-time.Duration(m) * time.Minute)
	}
	var err error
	if v := q.Get("to"); v != "" {
		if to, err = time.Parse(time.RFC3339, v); err != nil {
			WriteError(w, http.StatusBadRequest, "invalid_request", "to must be RFC 3339")
			return from, to, false
		}
		if q.Get("from") == "" {
			from = to.Add(-DefaultRange)
		}
	}
	if v := q.Get("from"); v != "" {
		if from, err = time.Parse(time.RFC3339, v); err != nil {
			WriteError(w, http.StatusBadRequest, "invalid_request", "from must be RFC 3339")
			return from, to, false
		}
	}
	if !from.Before(to) || to.Sub(from) > MaxRange {
		WriteError(w, http.StatusBadRequest, "invalid_request", "from must be before to, and the range at most 6 hours")
		return from, to, false
	}
	return from, to, true
}

func limit(w http.ResponseWriter, r *http.Request) (int, bool) {
	v := r.URL.Query().Get("limit")
	if v == "" {
		return DefaultLimit, true
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 || n > MaxLimit {
		WriteError(w, http.StatusBadRequest, "invalid_request", "limit must be between 1 and 200")
		return 0, false
	}
	return n, true
}

// encodeCursor makes an opaque next_cursor from the last row of a page.
func encodeCursor(t time.Time, id string) *string {
	c := base64.RawURLEncoding.EncodeToString([]byte(t.UTC().Format(time.RFC3339Nano) + "|" + id))
	return &c
}

func cursor(w http.ResponseWriter, r *http.Request) (*storage.Cursor, bool) {
	v := r.URL.Query().Get("cursor")
	if v == "" {
		return nil, true
	}
	raw, err := base64.RawURLEncoding.DecodeString(v)
	ts, id, found := strings.Cut(string(raw), "|")
	t, terr := time.Parse(time.RFC3339Nano, ts)
	if err != nil || !found || terr != nil || !utf8.ValidString(id) || strings.ContainsRune(id, 0) {
		WriteError(w, http.StatusBadRequest, "invalid_request", "invalid cursor")
		return nil, false
	}
	return &storage.Cursor{Time: t, ID: id}, true
}
