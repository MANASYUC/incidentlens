package httpapi

import (
	"net/http"

	"github.com/MANASYUC/incidentlens/internal/investigate"
	"github.com/MANASYUC/incidentlens/internal/queue"
	"github.com/MANASYUC/incidentlens/internal/scenarios"
	"github.com/MANASYUC/incidentlens/internal/storage"
	"github.com/MANASYUC/incidentlens/internal/telemetry"
)

// access is who may call an operation. The zero value is the safe one: a new
// operation needs a sign-in, whether or not its author thought about it.
type access int

const (
	forReaders access = iota
	forAdmins
	forSenders  // telemetry, with the ingest token
	forEveryone // must also be listed in public()
)

// operation is one method and path. The server registers its routes from the
// same list that OpenAPI describes, so the two cannot drift apart.
type operation struct {
	pattern string // "GET /v1/incidents/{id}"
	id      string
	tag     string
	summary string
	about   string
	access  access
	off     bool // not registered: a dependency is missing
	handler http.HandlerFunc

	query   []param
	body    any         // a value of the request's type
	returns map[int]any // the type of each good answer; nil for an empty one
	fails   []int       // on top of what its access and parameters imply
}

// text is an answer that is not JSON.
type text struct{}

// anything is JSON of no fixed shape.
type anything any

type param struct {
	name, about string
	schema      schema
}

var (
	timeParams = []param{
		{"minutes", "Look back this far from now. The default is 15.", schema{"type": "integer", "minimum": 1, "maximum": 360}},
		{"from", "Start of the range, instead of minutes. A range is at most 6 hours.", schema{"type": "string", "format": "date-time"}},
		{"to", "End of the range. The default is now.", schema{"type": "string", "format": "date-time"}},
	}
	serviceParam = param{"service", "Only this service, such as checkout or checkout@staging.", schema{"type": "string"}}
	limitParam   = param{"limit", "How many to return.", schema{"type": "integer", "minimum": 1, "maximum": MaxLimit, "default": DefaultLimit}}
	cursorParam  = param{"cursor", "next_cursor from the previous page.", schema{"type": "string"}}
)

func params(groups ...any) []param {
	var out []param
	for _, g := range groups {
		switch g := g.(type) {
		case param:
			out = append(out, g)
		case []param:
			out = append(out, g...)
		}
	}
	return out
}

func oneOf(values ...string) schema { return schema{"type": "string", "enum": values} }

func (s *Server) operations() []operation {
	noQueue, noStore, noIncidents := s.deps.Queue == nil, s.deps.Store == nil, s.deps.Incidents == nil
	noEvidence, noJobs, noAlerts := s.deps.Evidence == nil, s.deps.Investigations == nil, s.deps.Alerts == nil
	// Without an admin token nobody could call the actions, so they are off.
	noAdmin, noDemo := s.auth.AdminToken == "", !s.demoEnabled()
	return []operation{
		{pattern: "GET /healthz", id: "getHealth", tag: "Server", access: forEveryone, handler: s.handleHealth,
			summary: "Is the process running?", about: "Never touches the database.",
			returns: map[int]any{200: HealthResponse{}}},
		{pattern: "GET /readyz", id: "getReadiness", tag: "Server", access: forEveryone, handler: s.handleReady,
			summary: "Can it serve requests?", about: "Answers 503 while the database cannot be reached.",
			returns: map[int]any{200: HealthResponse{}, 503: HealthResponse{}}},
		{pattern: "GET /metrics", id: "getServerMetrics", tag: "Server", handler: s.handleServerMetrics,
			summary: "IncidentLens's own health numbers",
			about:   "In the Prometheus text format: requests, their durations, the queue, active incidents and alerts.",
			returns: map[int]any{200: text{}}},
		{pattern: "GET /v1/openapi.json", id: "getOpenAPI", tag: "Server", handler: s.handleOpenAPI,
			summary: "This description", about: "OpenAPI 3.1.",
			returns: map[int]any{200: new(anything)}},

		{pattern: "GET /v1/session", id: "getSession", tag: "Session", access: forEveryone, handler: s.handleGetSession,
			summary: "Who am I?", about: "Says whether a sign-in is needed, and which role the caller has.",
			returns: map[int]any{200: SessionResponse{}}},
		{pattern: "POST /v1/session", id: "signIn", tag: "Session", access: forEveryone, handler: s.handleSignIn,
			summary: "Sign in", about: "Exchanges a token for a session cookie. Ten wrong tokens in a minute block the caller for the rest of it.",
			body: SignInRequest{}, returns: map[int]any{200: SessionResponse{}}, fails: []int{401, 403, 429}},
		{pattern: "DELETE /v1/session", id: "signOut", tag: "Session", access: forEveryone, handler: s.handleSignOut,
			summary: "Sign out", about: "Clears the session cookie.",
			returns: map[int]any{200: SessionResponse{}}, fails: []int{403}},

		{pattern: "POST /v1/telemetry/batches", id: "sendBatch", tag: "Telemetry", access: forSenders, off: noQueue,
			handler: s.handleIngest, summary: "Send spans and logs",
			about: "202 means safely stored, not yet processed. Sending the same batch_id again changes nothing. " +
				"Programs that use OpenTelemetry send OTLP instead, which is not described here.",
			body: telemetry.Batch{}, returns: map[int]any{202: IngestResponse{}}, fails: []int{413, 422, 503}},
		{pattern: "GET /v1/ingestion", id: "getIngestion", tag: "Telemetry", off: noQueue, handler: s.handleIngestionStats,
			summary: "How the queue is doing", about: "Batches waiting, being worked on and given up, and the age of the oldest one.",
			returns: map[int]any{200: queue.Stats{}}},

		{pattern: "GET /v1/services", id: "listServices", tag: "Services", off: noStore, handler: s.handleServices,
			summary: "List services with their health", about: "Rates are over the range that was asked for.",
			query: timeParams, returns: map[int]any{200: ServicesResponse{}}},
		{pattern: "GET /v1/services/graph", id: "getServiceMap", tag: "Services", off: noStore, handler: s.handleGraph,
			summary: "Which service calls which", about: "Each edge has a sample trace, a failed one if any failed.",
			query: timeParams, returns: map[int]any{200: GraphResponse{}}},
		{pattern: "GET /v1/services/{service}/versions", id: "listVersions", tag: "Services", off: noStore, handler: s.handleVersions,
			summary: "Versions a service has run", about: "Newest first. A version that came back has two entries.",
			returns: map[int]any{200: VersionsResponse{}}},
		{pattern: "GET /v1/metrics", id: "listWindows", tag: "Services", off: noStore, handler: s.handleWindows,
			summary: "Requests, errors and latency over time", about: "One row per service and 30 seconds, with the verdict it was given.",
			query: params(timeParams, serviceParam), returns: map[int]any{200: WindowsResponse{}}},

		{pattern: "GET /v1/traces", id: "listTraces", tag: "Traces and logs", off: noStore, handler: s.handleTraces,
			summary: "Search traces", about: "Newest first.",
			query: params(timeParams, serviceParam,
				param{"status", "error: only traces with a failed span.", oneOf("error")},
				param{"min_duration_ms", "Only traces at least this long.", schema{"type": "number", "minimum": 0}},
				limitParam, cursorParam),
			returns: map[int]any{200: TracesResponse{}}},
		{pattern: "GET /v1/traces/{traceID}", id: "getTrace", tag: "Traces and logs", off: noStore, handler: s.handleTrace,
			summary: "One trace", about: "Its spans, its logs and the errors the code recorded, with stack traces.",
			returns: map[int]any{200: storage.Trace{}}, fails: []int{404}},
		{pattern: "GET /v1/logs", id: "listLogs", tag: "Traces and logs", off: noStore, handler: s.handleLogs,
			summary: "Search logs", about: "Newest first.",
			query: params(timeParams, serviceParam,
				param{"level", "This level or a more serious one.", oneOf("debug", "info", "warn", "error")},
				param{"trace_id", "Only logs of this trace.", schema{"type": "string", "pattern": traceIDRe.String()}},
				param{"q", "Only messages that contain this text.", schema{"type": "string", "maxLength": 200}},
				limitParam, cursorParam),
			returns: map[int]any{200: LogsResponse{}}},

		{pattern: "GET /v1/incidents", id: "listIncidents", tag: "Incidents", off: noIncidents, handler: s.handleIncidents,
			summary: "List incidents", about: "Newest first.",
			query:   params(param{"status", "active is open or recovering.", oneOf("active", "open", "recovering", "resolved")}, limitParam),
			returns: map[int]any{200: IncidentsResponse{}}},
		{pattern: "GET /v1/incidents/{id}", id: "getIncident", tag: "Incidents", off: noIncidents, handler: s.handleIncident,
			summary: "One incident", about: "Its timeline, related incidents and example requests.",
			returns: map[int]any{200: IncidentResponse{}}, fails: []int{404}},
		{pattern: "GET /v1/incidents/{id}/report", id: "getReport", tag: "Incidents", off: noEvidence, handler: s.handleReport,
			summary: "What probably caused it", about: "Every statement names the evidence it rests on. Written by fixed rules, not by AI.",
			returns: map[int]any{200: ReportResponse{}}, fails: []int{404}},
		{pattern: "POST /v1/incidents/{id}/close", id: "closeIncident", tag: "Incidents", access: forAdmins, off: noIncidents || noAdmin,
			handler: s.handleCloseIncident, summary: "Close an active incident", about: "For one that will not end by itself.",
			returns: map[int]any{204: nil}, fails: []int{404, 409}},

		{pattern: "GET /v1/incidents/{id}/investigations", id: "listInvestigations", tag: "AI investigations", off: noJobs,
			handler: s.handleInvestigations, summary: "AI investigations of an incident", about: "Newest first.",
			returns: map[int]any{200: InvestigationsResponse{}}},
		{pattern: "POST /v1/incidents/{id}/investigations", id: "startInvestigation", tag: "AI investigations", access: forAdmins, off: noJobs || noAdmin,
			handler: s.handleStartInvestigation, summary: "Ask Claude to investigate",
			about:   "Each one costs money. 200 means one is already on its way.",
			returns: map[int]any{200: investigate.Investigation{}, 202: investigate.Investigation{}}, fails: []int{404, 429, 503}},
		{pattern: "GET /v1/investigations/{id}", id: "getInvestigation", tag: "AI investigations", off: noJobs, handler: s.handleInvestigation,
			summary: "One AI investigation", about: "With the evidence that Claude was given.",
			returns: map[int]any{200: investigate.Investigation{}}, fails: []int{404}},

		{pattern: "GET /v1/alerts", id: "listAlerts", tag: "Alerts", off: noAlerts, handler: s.handleAlerts,
			summary: "Alerts that were sent", about: "Newest first. An address is shown only by its kind and host, because the rest of it is a secret.",
			query:   params(param{"incident_id", "Only alerts about this incident.", schema{"type": "integer", "minimum": 1}}, limitParam),
			returns: map[int]any{200: AlertsResponse{}}},
		{pattern: "POST /v1/alerts/test", id: "sendTestAlert", tag: "Alerts", access: forAdmins, off: noAlerts || noAdmin, handler: s.handleTestAlert,
			summary: "Send a test alert", about: "Answers before it is delivered; the list says how it went.",
			returns: map[int]any{202: TestAlertResponse{}}, fails: []int{409}},

		{pattern: "GET /v1/demo/status", id: "getDemo", tag: "Demo", off: noDemo, handler: s.handleDemoStatus,
			summary: "Failures the demo can play", about: "And the ones it has played.",
			returns: map[int]any{200: DemoStatusResponse{}}},
		{pattern: "POST /v1/demo/scenarios", id: "startScenario", tag: "Demo", access: forAdmins, off: noDemo, handler: s.handleStartScenario,
			summary: "Play a failure", about: "It ends by itself after duration_seconds, at most 600.",
			body: StartScenarioRequest{}, returns: map[int]any{201: scenarios.Run{}}, fails: []int{502}},
		{pattern: "POST /v1/demo/reset", id: "resetDemo", tag: "Demo", access: forAdmins, off: noDemo, handler: s.handleDemoReset,
			summary: "Stop the failure", about: "Puts every demo service back to normal.",
			returns: map[int]any{200: ResetResponse{}}, fails: []int{502}},
	}
}

// Routes returns the HTTP handler for the API.
func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	for _, op := range s.operations() {
		if op.off {
			continue
		}
		var h http.Handler = op.handler
		switch op.access {
		case forAdmins:
			h = s.auth.requireAdmin(op.handler)
		case forSenders:
			h = RequireBearer(s.deps.IngestToken, h)
		}
		mux.Handle(op.pattern, h)
	}
	// A browser sends the session cookie by itself, so requests that change
	// something must come from the dashboard's own origin.
	csrf := http.NewCrossOriginProtection()
	csrf.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		WriteError(w, http.StatusForbidden, "cross_origin", "cross-origin request refused")
	}))
	return s.logRequests(s.Observe("", csrf.Handler(s.auth.requireRead(mux))))
}
