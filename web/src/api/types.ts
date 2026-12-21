// Mirrors the Go JSON types in internal/storage and internal/httpapi.
// Keep these in sync when the API changes.

export type ServiceSummary = {
  name: string
  first_seen_at: string
  last_span_at: string | null
  requests: number
  errors: number
  error_rate: number | null
  rps: number
  p95_ms: number | null
  instrumented: boolean
}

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
  http_status: number | null
  peer_service: string | null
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
}

export type Trace = {
  trace_id: string
  spans: Span[]
  logs: LogRow[]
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
