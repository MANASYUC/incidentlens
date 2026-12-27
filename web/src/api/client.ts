import type { ApiErrorBody } from './types'

export class ApiError extends Error {
  status: number
  code: string
  requestId?: string
  constructor(status: number, code: string, message: string, requestId?: string) {
    super(message)
    this.status = status
    this.code = code
    this.requestId = requestId
  }
}

// Fired on any 401, so the app can ask the user to sign in again.
export const UNAUTHORIZED = 'incidentlens:unauthorized'

type Params = Record<string, string | number | boolean | undefined | null>

function query(params?: Params): string {
  if (!params) return ''
  const q = new URLSearchParams()
  for (const [k, v] of Object.entries(params)) {
    if (v !== undefined && v !== null && v !== '') q.set(k, String(v))
  }
  const s = q.toString()
  return s ? `?${s}` : ''
}

// All API calls go through /api, which Vite (dev) or the reverse proxy
// (deployment) forwards to the Go API.
export async function apiGet<T>(path: string, params?: Params, signal?: AbortSignal): Promise<T> {
  const res = await fetch(`/api${path}${query(params)}`, { signal })
  return parse<T>(res)
}

// Credentials travel in an HttpOnly session cookie, never in page code.
export async function apiSend<T>(method: 'POST' | 'DELETE', path: string, body?: unknown): Promise<T> {
  const res = await fetch(`/api${path}`, {
    method,
    headers: { 'Content-Type': 'application/json' },
    body: body === undefined ? undefined : JSON.stringify(body),
  })
  return parse<T>(res)
}

async function parse<T>(res: Response): Promise<T> {
  const text = await res.text()
  let data: unknown = null
  try {
    data = text ? JSON.parse(text) : null
  } catch {
    throw new ApiError(res.status, 'bad_response', unreachable(res.status) ?? `API returned non-JSON (HTTP ${res.status})`)
  }
  if (!res.ok) {
    if (res.status === 401) window.dispatchEvent(new Event(UNAUTHORIZED))
    const e = (data as ApiErrorBody | null)?.error
    throw new ApiError(res.status, e?.code ?? 'error', e?.message ?? unreachable(res.status) ?? `HTTP ${res.status}`, (data as ApiErrorBody | null)?.request_id)
  }
  return data as T
}

// A gateway error with no API error body means the proxy could not reach the
// API at all, which is worth saying in plain words.
function unreachable(status: number): string | undefined {
  return status === 502 || status === 504 ? `The API is not reachable (HTTP ${status})` : undefined
}
