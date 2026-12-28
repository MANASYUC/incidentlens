import { apiGet } from '../api/client'
import type { Edge, IncidentsResponse, MetricWindow, ServicesResponse } from '../api/types'
import { usePoll } from '../api/usePoll'
import { HealthBadge, StatusPill } from '../components/Health'
import { ServiceHistory } from '../components/ServiceHistory'
import { Loadable, PageHeader, RangeSelect } from '../components/Status'
import { ms, pct, when } from '../format'
import { duration } from '../lib/incidents'
import { rangeWords } from '../lib/range'
import { healthReason } from '../lib/status'
import { settled } from '../lib/strip'
import { href } from '../router'

// Service is one service's page: its health and why, its last minutes, who
// it talks to, and what happened to it before.
export function Service({ name, minutes, setMinutes }: { name: string; minutes: number; setMinutes: (m: number) => void }) {
  const services = usePoll((signal) => apiGet<ServicesResponse>('/v1/services', { minutes }, signal), [minutes])
  const metrics = usePoll((signal) => apiGet<{ windows: MetricWindow[] }>('/v1/metrics', { minutes, service: name }, signal), [minutes, name])
  const graph = usePoll((signal) => apiGet<{ edges: Edge[] }>('/v1/services/graph', { minutes }, signal), [minutes], 15000)
  const incidents = usePoll((signal) => apiGet<IncidentsResponse>('/v1/incidents', { limit: 200 }, signal), [], 15000)

  const back = { to: href(''), label: 'Overview' }
  const s = services.data?.services.find((x) => x.name === name)
  const edges = graph.data?.edges.filter((e) => e.from === name || e.to === name) ?? []
  const past = incidents.data?.incidents.filter((i) => i.service === name).slice(0, 10) ?? []
  const shown = settled(metrics.updatedAt?.getTime() ?? 0, minutes)

  if (services.data && !s) {
    return (
      <>
        <PageHeader title={name} back={back} />
        <div className="panel empty">No service called {name} has reported lately. A service leaves the list once its telemetry expires.</div>
      </>
    )
  }
  return (
    <>
      <PageHeader
        title={name}
        back={back}
        state={metrics}
        sub={s && <><HealthBadge health={s.health} incidentId={s.active_incident_id} /> {s.health !== 'healthy' && healthReason(s.health, s.health_reason)}</>}
      >
        <RangeSelect value={minutes} onChange={setMinutes} />
      </PageHeader>

      <section className="panel">
        <div className="panel-head">
          <h2>{rangeWords(minutes).replace('last', 'Last')}</h2>
          <span className="links">
            <a href={href('traces', { service: name, minutes: String(minutes) })}>Traces</a>
            <a href={href('traces', { service: name, status: 'error', minutes: String(minutes) })}>Failed traces</a>
            <a href={href('logs', { service: name, minutes: String(minutes) })}>Logs</a>
          </span>
        </div>
        <Loadable state={metrics}>
          {(m) => (
            <ServiceHistory service={name} windows={m.windows} {...shown}
              limits={{ errorRate: services.data?.rules.max_error_rate ?? 0.05, p95: s?.max_p95_ms ?? 500 }} />
          )}
        </Loadable>
      </section>

      {edges.length > 0 && (
        <section className="panel">
          <h2>Calls to and from {name}</h2>
          <table className="stack calls">
            <thead>
              <tr><th>Call</th><th className="num">Calls</th><th className="num">Failed</th><th className="num">p95</th><th>Example</th></tr>
            </thead>
            <tbody>
              {edges.map((e) => (
                <tr key={`${e.from} ${e.to}`}>
                  <td className="name"><Peer name={e.from} self={name} /> calls <Peer name={e.to} self={name} /></td>
                  <td className="num" data-label="Calls">{e.calls.toLocaleString()}</td>
                  <td className={`num ${e.errors ? 'bad' : ''}`} data-label="Failed">{pct(e.calls ? e.errors / e.calls : 0)}</td>
                  <td className="num" data-label="p95">{ms(e.p95_ms)}</td>
                  <td><a href={href(`traces/${e.sample_trace_id}`)}>{e.errors ? 'Failing trace' : 'Trace'}</a></td>
                </tr>
              ))}
            </tbody>
          </table>
        </section>
      )}

      <section className="panel">
        <h2>Incidents</h2>
        {past.length === 0 ? (
          <p className="muted">None recorded for {name}.</p>
        ) : (
          <ul className="rows">
            {past.map((i) => (
              <li key={i.incident_id}>
                <a href={href(`incidents/${i.incident_id}`)}>{i.title}</a>
                <StatusPill status={i.status} />
                <span className="muted">{when(i.opened_at)}, {i.resolved_at ? 'lasted' : 'open for'} {duration(i)}</span>
              </li>
            ))}
          </ul>
        )}
      </section>
    </>
  )
}

function Peer({ name, self }: { name: string; self: string }) {
  return name === self ? <>{name}</> : <a href={href(`services/${encodeURIComponent(name)}`)}>{name}</a>
}
