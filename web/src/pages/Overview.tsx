import { Suspense, type ReactNode } from 'react'
import { apiGet } from '../api/client'
import type { Incident, IncidentsResponse, IngestionStats, MetricWindow, ReportResponse, Rules, ServicesResponse, ServiceSummary } from '../api/types'
import { usePoll, type PollState } from '../api/usePoll'
import { AlertTrouble } from '../components/Alerts'
import { TimeChart } from '../components/charts'
import { HealthBadge, StatusPill } from '../components/Health'
import { Mark } from '../components/Marks'
import { EnvironmentSelect, ServiceName } from '../components/ServiceName'
import { Freshness, Loadable, RangeSelect } from '../components/Status'
import { Strip, StripKey } from '../components/Strip'
import { count, ms, num, pct, when } from '../format'
import { duration } from '../lib/incidents'
import { rangeWords } from '../lib/range'
import { headline, healthReason, type Headline as Words } from '../lib/status'
import { ALL, environments, inEnvironment } from '../lib/service'
import { rows, settled, strip } from '../lib/strip'
import { href } from '../router'

type Metrics = { windows: MetricWindow[] }

export function Overview({ minutes, setMinutes, env, setEnv, active }: {
  minutes: number
  setMinutes: (m: number) => void
  env: string
  setEnv: (e: string) => void
  active: PollState<IncidentsResponse>
}) {
  const services = usePoll((signal) => apiGet<ServicesResponse>('/v1/services', { minutes }, signal), [minutes])
  const metrics = usePoll((signal) => apiGet<Metrics>('/v1/metrics', { minutes }, signal), [minutes])
  const ingestion = usePoll((signal) => apiGet<IngestionStats>('/v1/ingestion', undefined, signal), [])
  const past = usePoll((signal) => apiGet<IncidentsResponse>('/v1/incidents', { status: 'resolved', limit: 5 }, signal), [], 15000)

  const all = active.data?.incidents ?? []
  const incidents = all.filter((i) => inEnvironment(i.service, env))
  const { from, to } = settled(metrics.updatedAt?.getTime() ?? 0, minutes)

  return (
    <Loadable state={services} empty={(d) => d.services.length === 0 && all.length === 0} emptyView={<Welcome />}>
      {(d) => {
        const shown = d.services.filter((s) => inEnvironment(s.name, env))
        const own = shown.filter((s) => s.instrumented)
        const others = shown.filter((s) => !s.instrumented)
        const windows = metrics.data?.windows.filter((w) => inEnvironment(w.service, env)) ?? []
        const old = past.data?.incidents.filter((i) => inEnvironment(i.service, env)) ?? []
        const elsewhere = all.length - incidents.length
        return (
          <>
            <Headline services={shown} active={active} incidents={incidents}>
              <Freshness state={services} />
              <EnvironmentSelect value={env} onChange={setEnv} options={environments(d.services.filter((s) => s.instrumented).map((s) => s.name))} />
              <RangeSelect value={minutes} onChange={setMinutes} />
            </Headline>

            <AlertTrouble />
            {incidents.length > 0 && <Active incidents={incidents} />}
            {elsewhere > 0 && (
              <p className="panel warn" role="status">
                {count(elsewhere, 'incident')} in other environments. <button className="link" onClick={() => setEnv(ALL)}>Show all environments</button>
              </p>
            )}

            <section className="panel">
              <h2>Services</h2>
              <ServiceTable services={own} windows={windows} rules={d.rules} from={from} to={to} minutes={minutes} />
              <StripKey />
              <p className="note">
                "Now" is the detector's latest verdict. Requests, failures and p95 cover the {rangeWords(minutes)}.
              </p>
              {others.length > 0 && (
                <p className="note">
                  Also called by these services, but not sending telemetry of {others.length === 1 ? 'its' : 'their'} own:{' '}
                  {others.map((s) => s.name).join(', ')}.
                </p>
              )}
            </section>

            {windows.length > 0 && (
              <Charts services={d.services.filter((s) => s.instrumented)} windows={windows} rules={d.rules} from={from} to={to} />
            )}

            {old.length > 0 && <Past incidents={old} />}
            {ingestion.data && <Ingestion s={ingestion.data} />}
          </>
        )
      }}
    </Loadable>
  )
}

function Headline({ services, active, incidents, children }: {
  services: ServiceSummary[]
  active: PollState<IncidentsResponse>
  incidents: Incident[]
  children: ReactNode
}) {
  // Never say "healthy" before knowing whether an incident is open.
  const h: Words = active.data
    ? headline(services, incidents)
    : { tone: 'muted', title: active.error ? 'Could not check for incidents' : 'Checking…', detail: active.error?.message }
  return (
    <header className="page-header headline">
      <div aria-live="polite">
        <h1>
          <Mark tone={h.tone} size={30} /> {h.title}
        </h1>
        {h.detail && <p className="sub">{h.detail}</p>}
      </div>
      <div className="header-tools">{children}</div>
    </header>
  )
}

function Active({ incidents }: { incidents: Incident[] }) {
  return (
    <section className="panel active-incidents" aria-label="Active incidents">
      {incidents.slice(0, 5).map((i, n) => (
        <ActiveIncident key={i.incident_id} i={i} explain={n < 3} />
      ))}
      {incidents.length > 5 && <a href={href('incidents', { status: 'active' })}>All {incidents.length} active incidents</a>}
    </section>
  )
}

// ActiveIncident adds the report's own first line, so the likely cause is on
// the first page and not two clicks away.
function ActiveIncident({ i, explain }: { i: Incident; explain: boolean }) {
  const rep = usePoll(
    (signal) => (explain ? apiGet<ReportResponse>(`/v1/incidents/${i.incident_id}/report`, undefined, signal) : Promise.resolve(undefined)),
    [i.incident_id, explain],
    30000,
  )
  return (
    <article>
      <h2>
        <a href={href(`incidents/${i.incident_id}`)}>{i.title}</a> <StatusPill status={i.status} />
        <span className="muted">for {duration(i)}</span>
      </h2>
      {rep.data && <p>{rep.data.report.summary}</p>}
    </article>
  )
}

function ServiceTable({ services, windows, rules, from, to, minutes }: {
  services: ServiceSummary[]
  windows: MetricWindow[]
  rules: Rules
  from: number
  to: number
  minutes: number
}) {
  return (
    <table className="services stack">
      <thead>
        <tr>
          <th>Service</th>
          <th>Now</th>
          <th className="strip-col">{rangeWords(minutes).replace('last', 'Last')}</th>
          <th className="num">Requests/s</th>
          <th className="num">Failed</th>
          <th className="num" title="95 of 100 requests were faster than this">p95</th>
        </tr>
      </thead>
      <tbody>
        {services.map((s) => (
          <tr key={s.name}>
            <td className="name"><a href={href(`services/${encodeURIComponent(s.name)}`)}><ServiceName name={s.name} /></a></td>
            <td className="now">
              <HealthBadge health={s.health} incidentId={s.active_incident_id} />
              {s.health !== 'healthy' && <span className="reason">{healthReason(s.health, s.health_reason)}</span>}
            </td>
            <td className="strip-col">{to > 0 && <Strip name={s.name} cells={strip(windows.filter((w) => w.service === s.name), from, to)} />}</td>
            <td className="num" data-label="Requests/s">{num(s.rps)}</td>
            <td className={`num ${(s.error_rate ?? 0) > rules.max_error_rate ? 'bad' : ''}`} data-label="Failed">{pct(s.error_rate)}</td>
            <td className={`num ${(s.p95_ms ?? 0) > s.max_p95_ms ? 'bad' : ''}`} data-label="p95">{ms(s.p95_ms)}</td>
          </tr>
        ))}
      </tbody>
    </table>
  )
}

const HUES = 8

// A service keeps its colour: they are given out in the order services were
// first seen, so a new service or a filter never repaints the others. Past
// eight, hues stop being tellable apart and the rest are grey.
function Charts({ services, windows, rules, from, to }: {
  services: ServiceSummary[]
  windows: MetricWindow[]
  rules: Rules
  from: number
  to: number
}) {
  const shown = new Set(windows.map((w) => w.service))
  const series = [...services]
    .sort((a, b) => a.first_seen_at.localeCompare(b.first_seen_at) || a.name.localeCompare(b.name))
    .map((s, i) => ({ key: s.name, color: i < HUES ? `var(--s${i + 1})` : 'var(--axis)' }))
    .filter((s) => shown.has(s.key))
  const limits = new Set(services.filter((s) => shown.has(s.name)).map((s) => s.max_p95_ms))
  const common = { series, from, to, sync: 'overview' }
  return (
    <section className="panel">
      <h2>Traffic</h2>
      <ul className="legend">
        {series.map((s) => (
          <li key={s.key}><i className="line-key" style={{ background: s.color }} /> {s.key}</li>
        ))}
      </ul>
      <Suspense fallback={<div className="charts-loading" />}>
        <div className="charts">
          <TimeChart {...common} title="Failed requests" data={rows(windows, from, to, (w) => w.error_rate)} format={pct} limit={rules.max_error_rate} />
          <TimeChart {...common} title="Response time, 95th percentile" data={rows(windows, from, to, (w) => w.p95_ms)} format={ms}
            limit={limits.size === 1 ? [...limits][0] : undefined} />
          <TimeChart {...common} title="Requests per second" data={rows(windows, from, to, (w) => w.rps)} format={num} />
        </div>
      </Suspense>
      <p className="note">One point per 30 seconds. A line breaks where no requests were recorded.</p>
    </section>
  )
}

function Past({ incidents }: { incidents: Incident[] }) {
  return (
    <section className="panel">
      <h2>Recent incidents</h2>
      <ul className="rows">
        {incidents.map((i) => (
          <li key={i.incident_id}>
            <a href={href(`incidents/${i.incident_id}`)}>{i.title}</a>
            <span className="muted">{when(i.opened_at)}, lasted {duration(i)}</span>
          </li>
        ))}
      </ul>
    </section>
  )
}

function Ingestion({ s }: { s: IngestionStats }) {
  const age = s.oldest_pending_age_seconds ?? 0
  if (s.failed > 0 || age > 30) {
    return (
      <div className="panel warn" role="status">
        {age > 30 && <p>Telemetry is arriving faster than it is processed: the oldest batch has waited {Math.round(age)} seconds, so this page is behind.</p>}
        {s.failed > 0 && <p>{count(s.failed, 'batch', 'batches')} of telemetry could not be processed. The runbook explains how to see why.</p>}
      </div>
    )
  }
  return (
    <p className="footnote">
      {s.items_last_5m > 0
        ? `Received ${count(s.items_last_5m, 'record')} in the last 5 minutes. ${s.pending === 0 ? 'None are waiting.' : `${count(s.pending, 'batch', 'batches')} waiting.`}`
        : 'No telemetry has arrived in the last 5 minutes.'}{' '}
      <a href={href('connect')}>Connect an app</a>
    </p>
  )
}

function Welcome() {
  return (
    <section className="panel empty welcome">
      <h1>Nothing has reported yet</h1>
      <p>IncidentLens watches any app that sends OpenTelemetry traces. Point one at it and its services appear here within seconds.</p>
      <a className="button primary" href={href('connect')}>Connect an app</a>
    </section>
  )
}
