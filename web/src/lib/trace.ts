import type { ExceptionRow, Span } from '../api/types'

type Row = { span: Span; depth: number }

// order walks the span tree depth-first so children sit under their parent.
// Spans whose parent never arrived become extra roots instead of vanishing.
export function order(spans: Span[]): Row[] {
  const ids = new Set(spans.map((s) => s.span_id))
  const kids = new Map<string, Span[]>()
  const roots: Span[] = []
  for (const s of spans) {
    if (s.parent_span_id && ids.has(s.parent_span_id)) {
      kids.set(s.parent_span_id, [...(kids.get(s.parent_span_id) ?? []), s])
    } else {
      roots.push(s)
    }
  }
  const byStart = (a: Span, b: Span) => a.start_time.localeCompare(b.start_time)
  const out: Row[] = []
  const walk = (s: Span, depth: number) => {
    out.push({ span: s, depth })
    for (const c of (kids.get(s.span_id) ?? []).sort(byStart)) walk(c, depth + 1)
  }
  for (const r of roots.sort(byStart)) walk(r, 0)
  return out
}

// isoParts splits an RFC 3339 time into whole epoch milliseconds and the
// sub-millisecond rest. Date.parse drops the rest, which made a 1.3 ms root
// span sit inside a "1.0 ms" trace and pushed tiny child spans off the end
// of the waterfall. Keeping the parts apart avoids float rounding at 1e12.
function isoParts(iso: string): [number, number] {
  const m = /\.(\d+)/.exec(iso)
  if (!m) return [Date.parse(iso), 0]
  const frac = Number(`0.${m[1]}`) * 1000 // fractional seconds in ms
  return [Date.parse(iso.replace(m[0], '')) + Math.floor(frac), frac - Math.floor(frac)]
}

// isoMs is the time in epoch milliseconds, sub-millisecond digits included.
export function isoMs(iso: string): number {
  const [whole, rest] = isoParts(iso)
  return whole + rest
}

// timeline places each span on a 0..100% track. The trace spans from the
// earliest start to the latest end, measured with sub-millisecond precision.
export function timeline(spans: Span[]) {
  const base = Math.min(...spans.map((s) => isoParts(s.start_time)[0]))
  const offset = (s: Span) => {
    const [whole, rest] = isoParts(s.start_time)
    return whole - base + rest
  }
  const start = Math.min(...spans.map(offset))
  const end = Math.max(...spans.map((s) => offset(s) + s.duration_ms))
  const total = Math.max(end - start, 0.001)
  const place = (s: Span) => {
    const left = ((offset(s) - start) / total) * 100
    const width = Math.max((s.duration_ms / total) * 100, 0.5)
    // A minimum-width bar near the end is shifted left so it stays visible.
    return { left: Math.min(left, 100 - width), width: Math.min(width, 100) }
  }
  return { total, place }
}

// errorsIn lists the distinct errors of a trace, or of one of its spans. The
// same error often arrives several times: on the span, in its log, and on
// each outer span it passed through. The one with the stack trace is kept.
export function errorsIn(rows: ExceptionRow[], spanId?: string): ExceptionRow[] {
  const out = new Map<string, ExceptionRow>()
  for (const e of rows) {
    if (spanId && e.span_id !== spanId) continue
    const key = JSON.stringify([e.service, e.type, e.message])
    const kept = out.get(key)
    if (!kept || (!kept.stacktrace && e.stacktrace)) out.set(key, e)
  }
  return [...out.values()]
}

export const errorName = (e: { type: string; message: string }) => [e.type, e.message].filter(Boolean).join(': ')
