import { CartesianGrid, Legend, Line, LineChart, ResponsiveContainer, Tooltip, XAxis, YAxis } from 'recharts'
import { apiGet } from '../api/client'
import type { Incident, IngestionStats, MetricWindow, ServiceSummary } from '../api/types'
import { usePoll } from '../api/usePoll'
import { HealthBadge, StatusPill } from '../components/Health'
import { Loadable, PageHeader, RangeSelect } from '../components/Status'
import { ago, ms, num, pct, time, windowLabel } from '../format'
import { axisProps, legendProps, tooltipProps } from '../components/chart'
import { href } from '../router'

const COLORS = ['#2563eb', '#db2777', '#16a34a', '#d97706', '#7c3aed', '#0891b2']

export function Overview({ minutes, setMinutes }: { minutes: number; setMinutes: (m: number) => void }) {
  const services = usePoll(
    (signal) => apiGet<{ services: ServiceSummary[] }>('/v1/services', { minutes }, signal),
    [minutes],
  )
  const metrics = usePoll(
    (signal) => apiGet<{ windows: MetricWindow[] }>('/v1/metrics', { minutes }, signal),
    [minutes],
  )
  const ingestion = usePoll((signal) => apiGet<IngestionStats>('/v1/ingestion', undefined, signal), [])
  const active = usePoll(
    (signal) => apiGet<{ incidents: Incident[] }>('/v1/incidents', { status: 'active', limit: 20 }, signal),
    [],
  )

  return (
    <>
      <PageHeader title="Overview" state={services}>
        <RangeSelect value={minutes} onChange={setMinutes} />
      </PageHeader>

      {active.data && active.data.incidents.length > 0 && <ActiveIncidents incidents={active.data.incidents} />}

      <Loadable state={services} empty={(d) => d.services.length === 0}>
        {(d) => <ServiceTable services={d.services} />}
      </Loadable>

      <Loadable state={metrics} empty={(d) => d.windows.length === 0}>
        {(d) => <Charts windows={d.windows} />}
      </Loadable>

      <Loadable state={ingestion}>{(s) => <IngestionPanel s={s} />}</Loadable>
    </>
  )
}

function ServiceTable({ services }: { services: ServiceSummary[] }) {
  return (
    <section className="panel">
      <h2>Services <span className="muted small">totals for the selected range</span></h2>
      <table>
        <thead>
          <tr>
            <th>Service</th>
            <th title="The detector's verdict from the latest 30-second windows">Health now</th>
            <th className="num">Requests/s</th>
            <th className="num" title="Averaged over the whole selected range">Error rate</th>
            <th className="num">p95</th>
            <th>Last telemetry</th>
            <th />
          </tr>
        </thead>
        <tbody>
          {services.map((s) => (
            <tr key={s.name}>
              <td>
                <strong>{s.name}</strong>
                {!s.instrumented && <span className="pill muted small">dependency</span>}
              </td>
              <td>{s.instrumented ? <HealthBadge health={s.health} reason={s.health_reason} incidentId={s.active_incident_id} /> : '—'}</td>
              <td className="num">{s.instrumented ? num(s.rps) : '—'}</td>
              <td className={`num ${s.error_rate && s.error_rate > 0.05 ? 'bad' : ''}`}>{pct(s.error_rate)}</td>
              <td className="num">{ms(s.p95_ms)}</td>
              <td>{s.instrumented ? ago(s.last_span_at) : 'observed via callers'}</td>
              <td>{s.instrumented && <a href={href('traces', { service: s.name })}>Traces</a>}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </section>
  )
}

function ActiveIncidents({ incidents }: { incidents: Incident[] }) {
  return (
    <section className="panel bad" role="alert">
      <h2>
        {incidents.length} active incident{incidents.length === 1 ? '' : 's'}
      </h2>
      <div className="banner">
        {incidents.map((i) => (
          <a key={i.incident_id} href={href(`incidents/${i.incident_id}`)} className="pill bad">
            #{i.incident_id} {i.title} · opened {ago(i.opened_at)} <StatusPill status={i.status} />
          </a>
        ))}
      </div>
    </section>
  )
}

// pivot turns per-service windows into one row per window for Recharts.
function pivot(windows: MetricWindow[], value: (w: MetricWindow) => number | null) {
  const rows = new Map<string, Record<string, number | string | null>>()
  for (const w of windows) {
    const row = rows.get(w.window_start) ?? { t: w.window_start }
    row[w.service] = value(w)
    rows.set(w.window_start, row)
  }
  return [...rows.values()].sort((a, b) => String(a.t).localeCompare(String(b.t)))
}

function Charts({ windows }: { windows: MetricWindow[] }) {
  const services = [...new Set(windows.map((w) => w.service))].sort()
  const charts = [
    { title: 'p95 latency (ms)', data: pivot(windows, (w) => w.p95_ms), fmt: (v: number) => `${Math.round(v)}` },
    { title: 'Error rate (%)', data: pivot(windows, (w) => w.error_rate * 100), fmt: (v: number) => `${v.toFixed(0)}` },
    { title: 'Requests per second', data: pivot(windows, (w) => w.rps), fmt: (v: number) => v.toFixed(1) },
  ]
  return (
    <section className="charts">
      {charts.map((c) => (
        <div className="panel" key={c.title}>
          <h2>{c.title}</h2>
          <ResponsiveContainer width="100%" height={200}>
            <LineChart data={c.data} margin={{ top: 5, right: 10, bottom: 0, left: -10 }}>
              <CartesianGrid strokeDasharray="3 3" opacity={0.3} />
              <XAxis dataKey="t" tickFormatter={time} minTickGap={40} {...axisProps} />
              <YAxis tickFormatter={c.fmt} {...axisProps} />
              <Tooltip {...tooltipProps} labelFormatter={(l) => windowLabel(String(l))} formatter={(v) => (typeof v === 'number' ? c.fmt(v) : v)} />
              <Legend {...legendProps} />
              {services.map((s, i) => (
                <Line key={s} dataKey={s} stroke={COLORS[i % COLORS.length]} dot={false} isAnimationActive={false} connectNulls={false} />
              ))}
            </LineChart>
          </ResponsiveContainer>
        </div>
      ))}
      <p className="note">
        Each point is one <strong>30-second window</strong> of inbound requests, so a short outage shows here at full
        height. A gap means no telemetry arrived in that window.
      </p>
    </section>
  )
}

function IngestionPanel({ s }: { s: IngestionStats }) {
  return (
    <section className="panel">
      <h2>Ingestion pipeline</h2>
      <div className="stats">
        <Stat label="Pending jobs" value={s.pending} />
        <Stat label="Oldest pending" value={s.oldest_pending_age_seconds === null ? '—' : `${s.oldest_pending_age_seconds.toFixed(1)} s`} />
        <Stat label="Failed jobs" value={s.failed} bad={s.failed > 0} />
        <Stat label="Items processed (5 min)" value={s.items_last_5m} />
      </div>
    </section>
  )
}

function Stat({ label, value, bad }: { label: string; value: number | string; bad?: boolean }) {
  return (
    <div className="stat">
      <div className={`stat-value ${bad ? 'bad' : ''}`}>{value}</div>
      <div className="stat-label">{label}</div>
    </div>
  )
}
