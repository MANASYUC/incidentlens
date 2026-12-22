import { apiGet } from '../api/client'
import type { Edge, ServiceSummary } from '../api/types'
import { usePoll } from '../api/usePoll'
import { Loadable, PageHeader, RangeSelect } from '../components/Status'
import { ms, pct } from '../format'
import { layers } from '../lib/graph'
import { href } from '../router'

type Graph = { nodes: string[]; edges: Edge[] }

const W = 170
const H = 54
const GX = 150
const GY = 56

export function ServiceMap({ minutes, setMinutes }: { minutes: number; setMinutes: (m: number) => void }) {
  const graph = usePoll((signal) => apiGet<Graph>('/v1/services/graph', { minutes }, signal), [minutes])
  const services = usePoll(
    (signal) => apiGet<{ services: ServiceSummary[] }>('/v1/services', { minutes }, signal),
    [minutes],
  )
  const health = new Map(services.data?.services.map((s) => [s.name, s]) ?? [])

  return (
    <>
      <PageHeader title="Service map" state={graph}>
        <RangeSelect value={minutes} onChange={setMinutes} />
      </PageHeader>
      <Loadable state={graph} empty={(g) => g.nodes.length === 0}>
        {(g) => {
          const depth = layers(g.nodes, g.edges)
          const cols = new Map<number, string[]>()
          for (const n of [...g.nodes].sort()) {
            const d = depth.get(n) ?? 0
            cols.set(d, [...(cols.get(d) ?? []), n])
          }
          const pos = new Map<string, { x: number; y: number }>()
          let maxRows = 1
          for (const [d, ns] of cols) {
            maxRows = Math.max(maxRows, ns.length)
            ns.forEach((n, i) => pos.set(n, { x: 20 + d * (W + GX), y: 20 + i * (H + GY) }))
          }
          // Spread each node's outgoing edges down its right side and incoming
          // edges down its left side, so no two edges share an end point and
          // each label gets its own row.
          const port = (edges: Edge[], end: (e: Edge) => string, other: (e: Edge) => string) => {
            const out = new Map<Edge, number>()
            const groups = new Map<string, Edge[]>()
            for (const e of edges) groups.set(end(e), [...(groups.get(end(e)) ?? []), e])
            for (const [n, es] of groups) {
              es.sort((p, q) => (pos.get(other(p))?.y ?? 0) - (pos.get(other(q))?.y ?? 0))
              es.forEach((e, i) => out.set(e, (pos.get(n)?.y ?? 0) + (H * (i + 1)) / (es.length + 1)))
            }
            return out
          }
          const outY = port(g.edges, (e) => e.from, (e) => e.to)
          const inY = port(g.edges, (e) => e.to, (e) => e.from)
          const width = 40 + cols.size * (W + GX) - GX
          const height = 40 + maxRows * (H + GY) - GY
          return (
            <section className="panel">
              <svg viewBox={`0 0 ${width} ${height}`} className="map" role="img" aria-label="Service dependency graph">
                <defs>
                  <marker id="arrow" viewBox="0 0 10 10" refX="10" refY="5" markerWidth="7" markerHeight="7" orient="auto">
                    <path d="M0,0 L10,5 L0,10 z" fill="currentColor" />
                  </marker>
                </defs>
                {g.edges.map((e) => {
                  const a = pos.get(e.from)!
                  const b = pos.get(e.to)!
                  const x1 = a.x + W
                  const y1 = outY.get(e) ?? a.y + H / 2
                  const x2 = b.x
                  const y2 = inY.get(e) ?? b.y + H / 2
                  const bad = e.errors > 0
                  const label = `${e.calls} · ${ms(e.p95_ms)}${bad ? ` · ${e.errors} err` : ''}`
                  return (
                    <a key={`${e.from}-${e.to}`} href={href(`traces/${e.sample_trace_id}`)}>
                      <title>{`${e.from} → ${e.to}: ${e.calls} calls, ${e.errors} errors, p95 ${ms(e.p95_ms)}. Click for a sample trace.`}</title>
                      <path d={`M${x1},${y1} C${x1 + GX / 2},${y1} ${x2 - GX / 2},${y2} ${x2},${y2}`}
                        className={`edge ${bad ? 'bad' : ''}`} markerEnd="url(#arrow)" />
                      {/* The label is a small badge centred on the curve's midpoint.
                          Its background hides the line underneath, so the two never
                          fight for the same pixels. */}
                      <g transform={`translate(${(x1 + x2) / 2},${(y1 + y2) / 2})`}>
                        <rect x={-label.length * 3.3 - 6} y={-9} width={label.length * 6.6 + 12} height={18} rx={9}
                          className={`edge-badge ${bad ? 'bad' : ''}`} />
                        <text y={4} className="edge-label">{label}</text>
                      </g>
                    </a>
                  )
                })}
                {g.nodes.map((n) => {
                  const p = pos.get(n)!
                  const s = health.get(n)
                  const er = s?.error_rate ?? 0
                  const cls = !s?.instrumented ? 'node dep' : s.health === 'degraded' || er > 0.05 ? 'node bad' : er > 0 ? 'node warn' : 'node ok'
                  return (
                    <g key={n} transform={`translate(${p.x},${p.y})`}>
                      <rect width={W} height={H} rx={8} className={cls} />
                      <text x={12} y={22} className="node-name">{n}</text>
                      <text x={12} y={40} className="node-meta">
                        {s?.instrumented ? `${pct(s.error_rate)} err · p95 ${ms(s.p95_ms)}` : 'not instrumented'}
                      </text>
                    </g>
                  )
                })}
              </svg>
              <p className="note">
                Colours cover the selected range. <strong>Red</strong>: the service is Degraded now, or more than 5% of its
                requests in the range failed. <strong>Amber</strong>: some requests failed. <strong>Green</strong>: none
                failed. <strong>Dashed</strong>: a dependency seen only through its callers. Edge labels show calls and
                p95; click an edge to open its most recent failing trace (or its latest call when none failed).
              </p>
            </section>
          )
        }}
      </Loadable>
    </>
  )
}
