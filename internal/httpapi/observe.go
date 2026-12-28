package httpapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// durationBuckets are upper limits in seconds, the usual ones for HTTP.
var durationBuckets = [...]float64{.005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10}

type requestKey struct {
	method, route string
	status        int
}

type durations struct {
	buckets [len(durationBuckets)]uint64 // not cumulative
	count   uint64
	sum     float64
}

// serverMetrics counts what this process has done since it started.
type serverMetrics struct {
	started time.Time

	mu       sync.Mutex
	requests map[requestKey]uint64
	took     map[string]*durations // by route
}

func newServerMetrics() *serverMetrics {
	return &serverMetrics{started: time.Now(), requests: map[requestKey]uint64{}, took: map[string]*durations{}}
}

func (m *serverMetrics) record(k requestKey, d time.Duration) {
	seconds := d.Seconds()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.requests[k]++
	t := m.took[k.route]
	if t == nil {
		t = &durations{}
		m.took[k.route] = t
	}
	t.count++
	t.sum += seconds
	if i, _ := slices.BinarySearch(durationBuckets[:], seconds); i < len(durationBuckets) {
		t.buckets[i]++
	}
}

// statusRecorder captures the status code a handler wrote.
type statusRecorder struct {
	http.ResponseWriter
	status int // 0 until something is written
}

func (r *statusRecorder) WriteHeader(code int) {
	if r.status == 0 {
		r.status = code
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach the real writer.
func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// Observe gives every request an ID, counts it for GET /metrics, and answers
// 500 when its handler panics. prefix goes before the route's name, to keep
// the OTLP receiver's /v1/traces apart from the API's.
func (s *Server) Observe(prefix string, next http.Handler) http.Handler {
	return s.requestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w}
		defer func() {
			p := recover()
			// net/http's own way to drop a connection is not a fault.
			err, _ := p.(error)
			if p != nil && !errors.Is(err, http.ErrAbortHandler) {
				s.logger.Error("panic while answering a request", "err", fmt.Sprint(p), "method", r.Method, "path", r.URL.Path,
					"request_id", w.Header().Get("X-Request-ID"), "stack", string(debug.Stack()))
				if rec.status == 0 {
					WriteError(rec, http.StatusInternalServerError, "internal", "internal error")
					p = nil
				} else {
					// Part of an answer is out. Cutting the connection is the
					// only way left to say that it is not whole.
					p = http.ErrAbortHandler
				}
			}
			s.metrics.record(requestKey{method(r), route(prefix, r), max(rec.status, 200)}, time.Since(start))
			if p != nil {
				panic(p)
			}
		}()
		next.ServeHTTP(rec, r)
	}))
}

// route is the pattern that matched, never the path itself: a caller could
// otherwise make this process remember as many names as they like.
func route(prefix string, r *http.Request) string {
	if _, path, ok := strings.Cut(r.Pattern, " "); ok {
		return prefix + path
	}
	return "other"
}

func method(r *http.Request) string {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions:
		return r.Method
	}
	return "other"
}

// logRequests logs one line per request.
func (s *Server) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w}
		next.ServeHTTP(rec, r)
		s.logger.Info("request",
			"request_id", w.Header().Get("X-Request-ID"),
			"method", r.Method,
			"path", r.URL.Path,
			"status", max(rec.status, 200),
			"duration_ms", time.Since(start).Milliseconds(),
		)
	})
}

// exposition writes the Prometheus text format.
type exposition struct{ strings.Builder }

func (e *exposition) family(name, kind, help string) {
	fmt.Fprintf(e, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, kind)
}

// sample writes one line. labels alternate between names and values.
func (e *exposition) sample(name string, value float64, labels ...string) {
	e.WriteString(name)
	for i := 0; i+1 < len(labels); i += 2 {
		e.WriteString(map[bool]string{true: "{", false: ","}[i == 0])
		// Go's quoting is the format's: \\, \" and \n.
		fmt.Fprintf(e, "%s=%s", labels[i], labelValue(labels[i+1]))
	}
	if len(labels) > 0 {
		e.WriteString("}")
	}
	fmt.Fprintf(e, " %s\n", strconv.FormatFloat(value, 'g', -1, 64))
}

func labelValue(v string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(v) + `"`
}

func (e *exposition) gauge(name, help string, value float64, labels ...string) {
	e.family(name, "gauge", help)
	e.sample(name, value, labels...)
}

// handleServerMetrics is GET /metrics. When the database is down it still
// answers with what the process itself knows.
func (s *Server) handleServerMetrics(w http.ResponseWriter, r *http.Request) {
	e := &exposition{}
	e.gauge("incidentlens_build_info", "The version that is running, as a label.", 1, "version", s.version)
	e.gauge("process_start_time_seconds", "When this process started, in Unix time.", float64(s.metrics.started.UnixMilli())/1000)
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	e.gauge("go_goroutines", "Goroutines that exist right now.", float64(runtime.NumGoroutine()))
	e.gauge("go_memstats_heap_alloc_bytes", "Heap memory in use.", float64(mem.HeapAlloc))
	s.metrics.write(e)
	s.writeDatabaseMetrics(r.Context(), e)
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	_, _ = io.WriteString(w, e.String())
}

func (m *serverMetrics) write(e *exposition) {
	m.mu.Lock()
	defer m.mu.Unlock()
	const requests, took = "incidentlens_http_requests_total", "incidentlens_http_request_duration_seconds"
	e.family(requests, "counter", "Requests answered, by route and status.")
	keys := make([]requestKey, 0, len(m.requests))
	for k := range m.requests {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b requestKey) int {
		if c := strings.Compare(a.route+" "+a.method, b.route+" "+b.method); c != 0 {
			return c
		}
		return a.status - b.status
	})
	for _, k := range keys {
		e.sample(requests, float64(m.requests[k]), "method", k.method, "route", k.route, "code", strconv.Itoa(k.status))
	}
	e.family(took, "histogram", "How long requests took, by route.")
	routes := make([]string, 0, len(m.took))
	for r := range m.took {
		routes = append(routes, r)
	}
	slices.Sort(routes)
	for _, r := range routes {
		t, sum := m.took[r], uint64(0)
		for i, limit := range durationBuckets {
			sum += t.buckets[i]
			e.sample(took+"_bucket", float64(sum), "route", r, "le", strconv.FormatFloat(limit, 'g', -1, 64))
		}
		e.sample(took+"_bucket", float64(t.count), "route", r, "le", "+Inf")
		e.sample(took+"_sum", t.sum, "route", r)
		e.sample(took+"_count", float64(t.count), "route", r)
	}
}

func (s *Server) writeDatabaseMetrics(ctx context.Context, e *exposition) {
	if s.db == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	up := 1.0
	fail := func(err error) bool {
		if err != nil {
			s.logger.Warn("could not read metrics from the database", "err", err)
			up = 0
		}
		return err != nil
	}
	if !fail(s.db.Ping(ctx)) && s.deps.Queue != nil {
		if st, err := s.deps.Queue.Stats(ctx); !fail(err) {
			const batches = "incidentlens_ingest_batches"
			e.family(batches, "gauge", "Batches of telemetry waiting, being worked on, and given up.")
			e.sample(batches, float64(st.Pending), "state", "pending")
			e.sample(batches, float64(st.Running), "state", "running")
			e.sample(batches, float64(st.Failed), "state", "failed")
			age := 0.0
			if st.OldestPendingAge != nil {
				age = *st.OldestPendingAge
			}
			e.gauge("incidentlens_ingest_oldest_pending_seconds", "Age of the oldest waiting batch. It grows when the worker is down or too slow.", age)
			e.gauge("incidentlens_ingest_items_last_5m", "Spans and logs processed in the last five minutes.", float64(st.ItemsLast5Min))
		}
	}
	if up == 1 && s.deps.Incidents != nil {
		if open, recovering, err := s.deps.Incidents.CountActive(ctx); !fail(err) {
			const active = "incidentlens_incidents_active"
			e.family(active, "gauge", "Incidents that have not ended.")
			e.sample(active, float64(open), "status", "open")
			e.sample(active, float64(recovering), "status", "recovering")
		}
	}
	if up == 1 && s.deps.Alerts != nil {
		if pending, sent, failed, err := s.deps.Alerts.CountLastDay(ctx); !fail(err) {
			const recent = "incidentlens_alerts_last_24h"
			e.family(recent, "gauge", "Alerts made in the last 24 hours: waiting, delivered, and given up.")
			e.sample(recent, float64(pending), "state", "pending")
			e.sample(recent, float64(sent), "state", "sent")
			e.sample(recent, float64(failed), "state", "failed")
		}
	}
	e.gauge("incidentlens_database_up", "1 when the database answered just now.", up)
}
