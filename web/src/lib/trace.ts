import type { Span } from '../api/types'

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

