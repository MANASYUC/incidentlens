import { apiGet } from '../api/client'
import type { Edge, ServicesResponse, ServiceSummary } from '../api/types'
import { usePoll } from '../api/usePoll'
import { EnvironmentSelect } from '../components/ServiceName'
import { Loadable, PageHeader, RangeSelect } from '../components/Status'
import { count, ms, num, pct } from '../format'
import { NODE, place } from '../lib/graph'
import { environments, inEnvironment } from '../lib/service'
import { healthReason } from '../lib/status'
import { href } from '../router'

type Graph = { nodes: string[]; edges: Edge[] }

export function ServiceMap({ minutes, setMinutes, env, setEnv }: {
  minutes: number
  setMinutes: (m: number) => void
  env: string
  setEnv: (e: string) => void
}) {
  const graph = usePoll((signal) => apiGet<Graph>('/v1/services/graph', { minutes }, signal), [minutes], 15000)
  const services = usePoll((signal) => apiGet<ServicesResponse>('/v1/services', { minutes }, signal), [minutes])
  const health = new Map(services.data?.services.map((s) => [s.name, s]) ?? [])

  const within = (n: string) => inEnvironment(n, env)
  const shown = {
    ...graph,
    data: graph.data && { nodes: graph.data.nodes.filter(within), edges: graph.data.edges.filter((e) => within(e.from) && within(e.to)) },
  }

  return (
    <>
      <PageHeader title="Service map" state={graph} sub="Who calls whom, from the requests in this time range.">
        <EnvironmentSelect value={env} onChange={setEnv} options={environments(graph.data?.nodes ?? [])} />
        <RangeSelect value={minutes} onChange={setMinutes} />
      </PageHeader>
      <Loadable state={shown} empty={(g) => g.nodes.length === 0}>
        {(g) => (
          <>
            <section className="panel">
              <Diagram g={g} health={health} />
              <p className="note">A red line had failed calls. Select it to open its latest failing trace.</p>
            </section>
            {g.edges.length > 0 && <section className="panel"><Calls edges={g.edges} /></section>}
          </>
        )}
      </Loadable>
    </>
  )
}

function Diagram({ g, health }: { g: Graph; health: Map<string, ServiceSummary> }) {
  const layout = place(g.nodes, g.edges)
  return (
    <div className="map-scroll" tabIndex={0} role="group" aria-label="Service map">
      <svg viewBox={`0 0 ${layout.width} ${layout.height}`} style={{ width: layout.width, height: layout.height }} className="map">
        <defs>
          {['', 'bad'].map((c) => (
            <marker key={c} id={`arrow${c}`} viewBox="0 0 10 10" refX="9" refY="5" markerWidth="7" markerHeight="7" orient="auto">
              <path d="M0,0 L10,5 L0,10 z" className={`arrow ${c}`} />
            </marker>
          ))}
        </defs>
        {layout.edges.map(({ edge: e, path, label }) => {
          const bad = e.errors > 0
          const text = bad ? `${e.errors.toLocaleString()} of ${e.calls.toLocaleString()} failed` : count(e.calls, 'call')
          const w = text.length * 6.6 + 18
          return (
            <a key={`${e.from} ${e.to}`} href={href(`traces/${e.sample_trace_id}`)} className="call"
              aria-label={`${e.from} calls ${e.to}: ${text}. Open a trace`}>
              <title>{`${e.from} calls ${e.to}: ${text}, p95 ${ms(e.p95_ms)}`}</title>
              <path d={path} className="hit" />
              <path d={path} className={`edge ${bad ? 'bad' : ''}`} markerEnd={`url(#arrow${bad ? 'bad' : ''})`} />
              <rect x={label.x - w / 2} y={label.y - 10} width={w} height={20} rx={10} className="edge-badge" />
              <text x={label.x} y={label.y + 4} className={`edge-label ${bad ? 'bad' : ''}`}>{text}</text>
            </a>
          )
        })}
        {[...layout.nodes].map(([n, p]) => {
          const s = health.get(n)
          const own = s?.instrumented
          const cls = !own ? 'dep' : s.health === 'degraded' ? 'bad' : s.health === 'healthy' ? 'ok' : 'quiet'
          const meta = !own ? 'sends no telemetry' : cls === 'bad' ? `${pct(s.error_rate)} failed` : cls === 'ok' ? `${num(s.rps)} requests/s` : 'too quiet to judge'
          const body = (
            <>
              <title>{own ? `${n}: ${healthReason(s.health, s.health_reason)}` : `${n} is seen only through its callers`}</title>
              <rect width={NODE.w} height={NODE.h} rx={6} className="box" />
              {own && <rect width={5} height={NODE.h - 16} x={8} y={8} rx={2.5} className="bar" />}
              <text x={own ? 24 : 14} y={25} className="node-name">{n.length > 19 ? `${n.slice(0, 18)}…` : n}</text>
              <text x={own ? 24 : 14} y={43} className="node-meta">{s?.health === 'no_data' && own ? 'no recent requests' : meta}</text>
            </>
          )
          return (
            <g key={n} transform={`translate(${p.x},${p.y})`} className={`node ${cls}`}>
              {own ? <a href={href(`services/${encodeURIComponent(n)}`)}>{body}</a> : body}
            </g>
          )
        })}
      </svg>
    </div>
  )
}

// Calls is the same information as a table: easier on a phone, and to read
// exact numbers from.
function Calls({ edges }: { edges: Edge[] }) {
  return (
    <table className="stack">
      <thead>
        <tr><th>Call</th><th className="num">Calls</th><th className="num">Failed</th><th className="num">p95</th><th>Example</th></tr>
      </thead>
      <tbody>
        {edges.map((e) => (
          <tr key={`${e.from} ${e.to}`}>
            <td className="name">{e.from} calls {e.to}</td>
            <td className="num" data-label="Calls">{e.calls.toLocaleString()}</td>
            <td className={`num ${e.errors ? 'bad' : ''}`} data-label="Failed">{pct(e.calls ? e.errors / e.calls : 0)}</td>
            <td className="num" data-label="p95">{ms(e.p95_ms)}</td>
            <td><a href={href(`traces/${e.sample_trace_id}`)}>{e.errors ? 'Failing trace' : 'Trace'}</a></td>
          </tr>
        ))}
      </tbody>
    </table>
  )
}
