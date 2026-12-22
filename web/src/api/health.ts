// Mirrors httpapi.HealthResponse in internal/httpapi/server.go.
export type HealthResponse = {
  status: 'ok' | 'unavailable'
  version: string
  database?: 'ok' | 'unreachable' | 'not_configured'
}
