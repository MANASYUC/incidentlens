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
const GX = 110
const GY = 40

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
                  const y1 = a.y + H / 2
                  const x2 = b.x
                  const y2 = b.y + H / 2
                  const bad = e.errors > 0
                  return (
                    <a key={`${e.from}-${e.to}`} href={href(`traces/${e.sample_trace_id}`)}>
                      <title>{`${e.from} → ${e.to}: ${e.calls} calls, ${e.errors} errors, p95 ${ms(e.p95_ms)}. Click for a sample trace.`}</title>
                      <path d={`M${x1},${y1} C${x1 + GX / 2},${y1} ${x2 - GX / 2},${y2} ${x2},${y2}`}
                        className={`edge ${bad ? 'bad' : ''}`} markerEnd="url(#arrow)" />
                      <text x={(x1 + x2) / 2} y={(y1 + y2) / 2 - 6} className="edge-label">
                        {e.calls} · {ms(e.p95_ms)}
                        {bad ? ` · ${e.errors} err` : ''}
                      </text>
                    </a>
                  )
                })}
                {g.nodes.map((n) => {
                  const p = pos.get(n)!
                  const s = health.get(n)
                  const er = s?.error_rate ?? 0
                  const cls = !s?.instrumented ? 'node dep' : er > 0.05 ? 'node bad' : er > 0 ? 'node warn' : 'node ok'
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
              <p className="muted small">
                Edges come from client spans that named the service they called. Label: calls · p95. Click an edge to
                open a trace that contains it.
              </p>
            </section>
          )
        }}
      </Loadable>
    </>
  )
}
