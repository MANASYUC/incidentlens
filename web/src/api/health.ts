// Mirrors httpapi.HealthResponse in internal/httpapi/server.go.
// If you change one, change the other.
export type HealthResponse = {
  status: 'ok' | 'unavailable'
  version: string
  database?: 'ok' | 'unreachable' | 'not_configured'
}

export async function fetchReady(signal?: AbortSignal): Promise<HealthResponse> {
  const res = await fetch('/api/readyz', { signal })
  // A 503 still carries a JSON body describing what is wrong.
  if (!res.ok && res.status !== 503) {
    throw new Error(`API returned ${res.status}`)
  }
  return (await res.json()) as HealthResponse
}
