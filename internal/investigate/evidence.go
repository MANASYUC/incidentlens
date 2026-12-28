// Package investigate gathers the evidence behind an incident and writes
// reports about it.
//
// Every report, deterministic or AI-written, is built from one Evidence
// bundle. Each item in the bundle has a stable ID (metric:…, span:…, log:…,
// release:…, incident:…), and a report may only cite IDs that are in its bundle.
// Validate enforces that, so a reader can open the exact record behind every
// claim.
package investigate

import (
	"time"

	"github.com/MANASYUC/incidentlens/internal/incidents"
)

// Bundle caps. They keep the evidence small enough to read, and to send to
// a model, whatever the traffic volume.
const (
	BaselineWindows   = 10   // healthy windows looked at before the incident
	MaxBadSpans       = 2000 // failing or slow requests classified
	MaxExampleSpans   = 3    // example spans kept per cause
	MaxLogGroups      = 5    // distinct warning/error messages kept
	MaxRelated        = 5    // related incidents kept
	MaxMessageRunes   = 300  // longer log messages are cut
	MaxDependencies   = 8    // dependencies listed
	slowShareOfParent = 0.5  // a call is "the slow part" above this share of its request
)

// Evidence is everything a report about one incident may use.
type Evidence struct {
	Incident incidents.Incident `json:"incident"`
	// From and To bound the telemetry examined: the incident's unhealthy
	// windows plus one window each side.
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
	// Rules are the detector thresholds, so a reader can tell what counted
	// as unhealthy.
	Rules RuleSummary `json:"rules"`

	Baseline Baseline         `json:"baseline"`
	Windows  []EvidenceWindow `json:"windows"`
	// Problem is what made the windows unhealthy: "errors", "latency" or both.
	// It is "silence" for a service that stopped reporting.
	Problem []string `json:"problem"`

	// Causes classifies every failing or slow request of the service in
	// the window by where it went wrong.
	Causes   []Cause `json:"causes"`
	BadSpans int     `json:"bad_spans"`
	// Truncated is true when more than MaxBadSpans requests qualified.
	Truncated bool `json:"truncated"`

	// Silence is set for an incident about a service that stopped reporting.
	Silence *Silence `json:"silence,omitempty"`

	// Exceptions are the errors recorded in the requests that went wrong.
	Exceptions []ErrorGroup `json:"exceptions"`
	// Version is what the service ran when the trouble began, or "" if it does
	// not say. Releases are new versions that started shortly before.
	Version  string    `json:"version,omitempty"`
	Releases []Release `json:"releases"`

	Logs         []LogGroup        `json:"logs"`
	Dependencies []Dependency      `json:"dependencies"`
	Callers      []Dependency      `json:"callers"`
	Related      []RelatedIncident `json:"related"`

	// Gaps lists what the bundle cannot show.
	Gaps []string `json:"gaps"`
}

// newEvidence has empty lists, so that none of them is null in JSON, also
// when stored evidence is read that is older than one of the lists.
func newEvidence() *Evidence {
	return &Evidence{
		Baseline: Baseline{IDs: []string{}},
		Problem:  []string{}, Causes: []Cause{}, Logs: []LogGroup{}, Windows: []EvidenceWindow{},
		Dependencies: []Dependency{}, Callers: []Dependency{}, Related: []RelatedIncident{}, Gaps: []string{},
		Exceptions: []ErrorGroup{}, Releases: []Release{},
	}
}

// RuleSummary is the subset of detector rules a reader needs.
type RuleSummary struct {
	MaxErrorRate float64 `json:"max_error_rate"`
	MaxP95Ms     float64 `json:"max_p95_ms"`
}

// Baseline summarizes the windows before the incident.
type Baseline struct {
	Windows   int      `json:"windows"`
	Requests  int      `json:"requests"`
	ErrorRate *float64 `json:"error_rate"`
	// P95Ms is the median of the windows' p95 values.
	P95Ms *float64 `json:"p95_ms"`
	IDs   []string `json:"ids"`
}

// EvidenceWindow is one 30-second window of the incident's service.
type EvidenceWindow struct {
	ID           string    `json:"id"`
	WindowStart  time.Time `json:"window_start"`
	RequestCount int       `json:"request_count"`
	ErrorRate    float64   `json:"error_rate"`
	P95Ms        *float64  `json:"p95_ms"`
	Unhealthy    bool      `json:"unhealthy"`
}

// Cause groups failing or slow requests by where they went wrong.
type Cause struct {
	// Kind is "errors" or "latency".
	Kind string `json:"kind"`
	// Where is "self" when the service's own work failed or was slow, or
	// "dependency" when a call it made did.
	Where string `json:"where"`
	// Dependency names the callee when Where is "dependency".
	Dependency string `json:"dependency,omitempty"`
	// Instrumented is false when the dependency sends no telemetry of its
	// own (a database, say), so nothing inside it can be seen.
	Instrumented bool   `json:"instrumented"`
	Operation    string `json:"operation,omitempty"`
	Count        int    `json:"count"`
	// Broken counts the requests whose trace is missing spans, so a call they
	// made may be hidden.
	Broken int     `json:"broken,omitempty"`
	Share  float64 `json:"share"` // of this Kind's requests
	// MedianCallMs is the median duration of the blamed call (dependency
	// causes) or of the request (self causes).
	MedianCallMs float64       `json:"median_call_ms"`
	Examples     []SpanExample `json:"examples"`
}

// SpanExample is one request cited for a cause.
type SpanExample struct {
	ID         string    `json:"id"` // the request (server) span
	CallID     string    `json:"call_id,omitempty"`
	TraceID    string    `json:"trace_id"`
	Operation  string    `json:"operation"`
	StartTime  time.Time `json:"start_time"`
	DurationMs float64   `json:"duration_ms"`
	Status     string    `json:"status"`
	HTTPStatus *int      `json:"http_status"`
	// CallMs is the blamed call's duration, for dependency causes.
	CallMs *float64 `json:"call_ms,omitempty"`
}

// Silence describes a service that stopped reporting, and what the services
// that call it saw afterwards.
type Silence struct {
	// LastWindow is the last window with requests; RequestsPerSec the usual
	// rate in the ten minutes up to it.
	LastWindow     string    `json:"last_window"`
	LastSeen       time.Time `json:"last_seen"`
	RequestsPerSec float64   `json:"requests_per_second"`
	// CallsSince and FailedSince count other services' calls to it after it
	// went quiet. Callers names those services.
	CallsSince  int           `json:"calls_since"`
	FailedSince int           `json:"failed_since"`
	Callers     []string      `json:"callers"`
	Examples    []SpanExample `json:"examples"`
}

// LogGroup is one distinct warning or error message.
type LogGroup struct {
	Level     string    `json:"level"`
	Message   string    `json:"message"`
	Count     int       `json:"count"`
	First     time.Time `json:"first"`
	Last      time.Time `json:"last"`
	ExampleID string    `json:"example_id"`
	TraceID   *string   `json:"trace_id"`
}

// Dependency is one service this service called (or that called it) in
// the window.
type Dependency struct {
	Service      string   `json:"service"`
	Calls        int      `json:"calls"`
	Errors       int      `json:"errors"`
	P95Ms        *float64 `json:"p95_ms"`
	Instrumented bool     `json:"instrumented"`
}

// RelatedIncident is an overlapping incident on a service that shares
// traces with this one.
type RelatedIncident struct {
	ID           string `json:"id"`
	IncidentID   int64  `json:"incident_id"`
	Service      string `json:"service"`
	Status       string `json:"status"`
	SharedTraces int    `json:"shared_traces"`
	// Relation is "dependency" when this service calls it, "caller" when it
	// calls this service, or "shared" when they only share traces.
	Relation string `json:"relation"`
}

// IncidentEvidenceID is a stable ID for an incident.
func IncidentEvidenceID(id int64) string { return "incident:" + itoa(id) }

// IDs returns every citable ID in the bundle.
func (e *Evidence) IDs() map[string]bool {
	ids := map[string]bool{IncidentEvidenceID(e.Incident.IncidentID): true}
	for _, id := range e.Baseline.IDs {
		ids[id] = true
	}
	for _, w := range e.Windows {
		ids[w.ID] = true
	}
	for _, c := range e.Causes {
		for _, x := range c.Examples {
			ids[x.ID] = true
			if x.CallID != "" {
				ids[x.CallID] = true
			}
		}
	}
	if s := e.Silence; s != nil {
		if s.LastWindow != "" {
			ids[s.LastWindow] = true
		}
		for _, x := range s.Examples {
			ids[x.ID] = true
		}
	}
	for _, l := range e.Logs {
		ids[l.ExampleID] = true
	}
	for _, x := range e.Exceptions {
		ids[x.ExampleID] = true
	}
	for _, r := range e.Releases {
		ids[r.ID] = true
	}
	for _, r := range e.Related {
		ids[r.ID] = true
	}
	return ids
}
