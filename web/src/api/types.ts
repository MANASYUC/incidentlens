// Mirrors the Go JSON types in internal/storage and internal/httpapi.
// Keep these in sync when the API changes.

export type ServiceSummary = {
  name: string // "checkout", or "checkout@staging" outside production
  environment: string // "" for production
  first_seen_at: string
  last_span_at: string | null
  requests: number
  errors: number
  error_rate: number | null
  rps: number
  p95_ms: number | null
  instrumented: boolean
  health: Health
  health_reason: string | null
  active_incident_id: number | null
  max_p95_ms: number
  version: string | null
  version_since: string | null
}

// One stretch of time in which a version of a service was running.
export type Version = { version: string; since: string; last_seen: string }

// The detector's limits. Lists return the general ones, an incident those of
// its own service.
export type Rules = {
  max_error_rate: number
  max_p95_ms: number
  min_requests: number
  min_bad: number
  open_after: number
  resolve_after: number
  window_seconds: number
}

export type ServicesResponse = { services: ServiceSummary[]; rules: Rules }

export type Health = 'healthy' | 'degraded' | 'low_traffic' | 'no_data' | 'unknown'

export type Edge = {
  from: string
  to: string
  calls: number
  errors: number
  p95_ms: number | null
  sample_trace_id: string
}

export type MetricWindow = {
  id: string
  service: string
  window_start: string
  request_count: number
  error_count: number
  error_rate: number
  rps: number
  p50_ms: number | null
  p95_ms: number | null
  // The detector's judgement; null until it has made one.
  verdict: 'healthy' | 'unhealthy' | 'insufficient' | null
  verdict_reason: string | null
}

export type TraceSummary = {
  trace_id: string
  root_service: string
  root_operation: string
  start_time: string
  duration_ms: number
  span_count: number
  services: string[]
  has_error: boolean
  complete: boolean
}

export type Span = {
  id: string
  trace_id: string
  span_id: string
  parent_span_id: string | null
  service: string
  operation: string
  kind: 'server' | 'client' | 'internal'
  start_time: string
  end_time: string
  duration_ms: number
  status: 'ok' | 'error'
  status_message: string | null
  http_status: number | null
  peer_service: string | null
  version: string | null
  attributes?: Record<string, string>
}

export type LogRow = {
  id: string
  event_id: string
  recorded_at: string
  service: string
  level: 'debug' | 'info' | 'warn' | 'error'
  message: string
  trace_id: string | null
  span_id: string | null
  attributes?: Record<string, string>
  exception: ExceptionInfo | null
}

// What the code said about an error.
export type ExceptionInfo = { type: string; message: string; stacktrace: string }

export type ExceptionRow = ExceptionInfo & { id: string; recorded_at: string; service: string; span_id: string | null }

export type Trace = {
  trace_id: string
  spans: Span[]
  logs: LogRow[]
  exceptions: ExceptionRow[]
  missing_parents: string[]
}

export type IngestionStats = {
  pending: number
  running: number
  failed: number
  done_last_5m: number
  items_last_5m: number
  oldest_pending_age_seconds: number | null
}

export type ApiErrorBody = {
  error: { code: string; message: string; details?: string[] }
  request_id: string
}

export type IncidentStatus = 'open' | 'recovering' | 'resolved'

export type Incident = {
  incident_id: number
  fingerprint: string
  service: string
  // health: over a limit. silence: a busy service stopped reporting.
  kind: 'health' | 'silence'
  status: IncidentStatus
  title: string
  opened_at: string
  updated_at: string
  resolved_at: string | null
  first_window: string
  last_window: string
  peak_error_rate: number
  peak_p95_ms: number | null
}

export type IncidentEvent = {
  recorded_at: string
  kind: 'opened' | 'unhealthy' | 'silent' | 'recovering' | 'reopened' | 'resolved' | 'closed'
  message: string
  window_start: string | null
  request_count: number | null
  error_rate: number | null
  p95_ms: number | null
  evidence_id?: string
}

export type RelatedIncident = Incident & { shared_traces: number; sample_trace_id: string }

export type SampleTrace = {
  trace_id: string
  operation: string
  start_time: string
  duration_ms: number
  status: 'ok' | 'error'
  http_status: number | null
}

export type IncidentDetail = Incident & {
  events: IncidentEvent[]
  related: RelatedIncident[]
  sample_traces: SampleTrace[]
  rules: Rules
}

export type IncidentsResponse = { incidents: Incident[]; rules: Rules }

export type Scenario = { name: string; title: string; description: string; expected: string }

export type ScenarioRun = {
  run_id: number
  scenario: string
  params: { duration_seconds: number }
  started_at: string
  ends_at: string
  stopped_at: string | null
  active: boolean
}

// GET /v1/incidents/{id}/report
export type Confidence = 'low' | 'medium' | 'high'

export type Statement = { text: string; evidence_ids: string[] }

export type Hypothesis = {
  description: string
  confidence: Confidence
  evidence_ids: string[]
  reasoning: string
}

export type Report = {
  summary: string
  observed_impact: Statement
  hypotheses: Hypothesis[]
  recommended_checks: string[]
  limitations: string[]
  inconclusive: boolean
}

export type EvidenceLog = {
  level: string
  message: string
  count: number
  first: string
  last: string
  example_id: string
  trace_id: string | null
}

// One distinct error, as recorded in the requests that went wrong.
export type EvidenceError = {
  service: string
  type: string
  message: string
  requests: number
  first: string
  last: string
  example_id: string
  trace_id: string | null
  stacktrace?: string
}

// A version that began to run shortly before the trouble.
export type EvidenceRelease = {
  id: string
  service: string
  version: string
  previous: string
  since: string
  seconds_before: number
  requests: number
  bad: number
  previous_requests: number
  previous_bad: number
}

export type Evidence = {
  from: string
  to: string
  problem: string[]
  bad_spans: number
  logs: EvidenceLog[]
  // Missing from reports saved by older versions.
  exceptions?: EvidenceError[] | null
  releases?: EvidenceRelease[] | null
}

export type ReportResponse = {
  kind: 'deterministic' | 'ai'
  report: Report
  evidence: Evidence
  problems: Problem[]
  saved_at: string | null // set once the incident has ended and the report is kept
}

export type Problem = { field: string; message: string }

export type Investigation = {
  investigation_id: number
  incident_id: number
  state: 'pending' | 'running' | 'succeeded' | 'failed'
  attempts: number
  model: string
  report: Report | null
  problems: Problem[]
  warnings: Problem[]
  error: string | null
  input_tokens: number | null
  output_tokens: number | null
  duration_ms: number | null
  created_at: string
  started_at: string | null
  finished_at: string | null
  evidence?: Evidence
}

export type InvestigationsResponse = { enabled: boolean; model?: string; investigations: Investigation[] }

export type AlertPlace = { kind: 'slack' | 'discord' | 'webhook'; host: string }

export type Alert = {
  alert_id: number
  kind: 'opened' | 'resolved' | 'closed' | 'test'
  incident_id: number | null
  state: 'pending' | 'sent' | 'failed'
  attempts: number
  error: string | null
  created_at: string
  sent_at: string | null
  target: AlertPlace
}

export type AlertsResponse = { targets: AlertPlace[]; alerts: Alert[] }
