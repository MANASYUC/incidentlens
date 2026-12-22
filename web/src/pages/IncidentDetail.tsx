import type { ReactNode } from 'react'
import { CartesianGrid, Legend, Line, LineChart, ReferenceArea, ReferenceLine, ResponsiveContainer, Tooltip, XAxis, YAxis } from 'recharts'
import { apiGet } from '../api/client'
import type { IncidentDetail as Detail, MetricWindow } from '../api/types'
import { usePoll } from '../api/usePoll'
import { StatusPill } from '../components/Health'
import { Loadable, PageHeader } from '../components/Status'
import { ms, pct, shortId, time, windowLabel } from '../format'
import { axisProps, legendProps, tooltipProps } from '../components/chart'
import { duration, metricRange } from '../lib/incidents'
import { Investigation } from '../components/Investigation'
import { href } from '../router'

export function IncidentDetail({ id }: { id: string }) {
  const inc = usePoll((signal) => apiGet<Detail>(`/v1/incidents/${encodeURIComponent(id)}`, undefined, signal), [id])
  return (
    <>
      <PageHeader title={`Incident #${id}`} state={inc}>
        <a href={href('incidents')}>All incidents</a>
      </PageHeader>
      <Loadable state={inc}>{(d) => <Body d={d} />}</Loadable>
    </>
  )
}

function Body({ d }: { d: Detail }) {
  return (
    <>
      <section className={`panel incident-summary ${d.status}`}>
        <h2>
          {d.title} <StatusPill status={d.status} />
        </h2>
        <div className="stats">
          <Stat label="Service" value={<a href={href('traces', { service: d.service })}>{d.service}</a>} />
          <Stat label="Opened" value={time(d.opened_at)} sub={new Date(d.opened_at).toLocaleDateString()} />
          <Stat label={d.resolved_at ? 'Lasted' : 'Open for'} value={duration(d)}
            sub={d.resolved_at ? `resolved ${time(d.resolved_at)}` : undefined} />
          <Stat label="Peak error rate" value={pct(d.peak_error_rate)} bad={d.peak_error_rate > 0.05} />
          <Stat label="Peak p95" value={ms(d.peak_p95_ms)} bad={(d.peak_p95_ms ?? 0) > 500} />
        </div>
        <p className="note">
          Fingerprint <code>{d.fingerprint}</code>. One unresolved incident per fingerprint, so a lasting problem updates this
          incident instead of opening new ones.
        </p>
      </section>

      <Investigation id={d.incident_id} active={d.status !== 'resolved'} />

      <MetricsChart d={d} />

      <section className="panel">
        <h2>Timeline</h2>
        <table>
          <thead>
            <tr>
              <th>Time</th>
              <th>Event</th>
              <th>What the detector saw</th>
              <th className="num">Requests</th>
              <th className="num">Error rate</th>
              <th className="num">p95</th>
            </tr>
          </thead>
          <tbody>
            {d.events.map((e, i) => (
              <tr key={i}>
                <td className="time">{time(e.recorded_at)}</td>
                <td>
                  <span className={`pill ${e.kind === 'resolved' ? 'ok' : e.kind === 'recovering' ? 'warn' : 'bad'}`}>{e.kind}</span>
                </td>
                <td>{e.message}</td>
                <td className="num">{e.request_count ?? '—'}</td>
                <td className="num">{pct(e.error_rate)}</td>
                <td className="num">{ms(e.p95_ms)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </section>

      <section className="panel">
        <h2>Example requests</h2>
        {d.sample_traces.length === 0 ? (
          <p className="muted">No inbound spans are stored for this window (they may have aged out of retention).</p>
        ) : (
          <table>
            <thead>
              <tr>
                <th>Trace</th>
                <th>Operation</th>
                <th>Time</th>
                <th className="num">Duration</th>
                <th>Status</th>
              </tr>
            </thead>
            <tbody>
              {d.sample_traces.map((t) => (
                <tr key={t.trace_id}>
                  <td className="mono">
                    <a href={href(`traces/${t.trace_id}`)}>{shortId(t.trace_id)}</a>
                  </td>
                  <td>{t.operation}</td>
                  <td>{time(t.start_time)}</td>
                  <td className="num">{ms(t.duration_ms)}</td>
                  <td>
                    <span className={`pill ${t.status === 'error' ? 'bad' : 'ok'}`}>{t.http_status ?? t.status}</span>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </section>

      <section className="panel">
        <h2>Related incidents</h2>
        {d.related.length === 0 ? (
          <p className="muted">No other incident overlapped in time and shared traces with this one.</p>
        ) : (
          <>
            <p className="muted small">
              Incidents on other services that overlapped in time and appeared in the same traces. Shared traces show the
              services are connected; they do not show which one caused the other.
            </p>
            <table>
              <tbody>
                {d.related.map((r) => (
                  <tr key={r.incident_id}>
                    <td>
                      <a href={href(`incidents/${r.incident_id}`)}>
                        #{r.incident_id} {r.title}
                      </a>{' '}
                      <StatusPill status={r.status} />
                    </td>
                    <td>{r.shared_traces} shared traces</td>
                    <td>
                      <a href={href(`traces/${r.sample_trace_id}`)}>Example trace</a>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </>
        )}
      </section>
    </>
  )
}

function MetricsChart({ d }: { d: Detail }) {
  const range = metricRange(d)
  const m = usePoll(
    (signal) => apiGet<{ windows: MetricWindow[] }>('/v1/metrics', { service: d.service, ...range }, signal),
    [d.service, d.first_window, d.resolved_at],
    d.resolved_at ? 0 : 10000,
  )
  const rows = (m.data?.windows ?? []).map((w) => ({ t: w.window_start, p95: w.p95_ms, err: w.error_rate * 100 }))
  // The chart's x axis is categorical, so shade between actual row values,
  // through the end of the last unhealthy window (the next row's start).
  const first = new Date(d.first_window).getTime()
  const last = new Date(d.last_window).getTime()
  const inside = rows.filter((r) => {
    const t = new Date(r.t).getTime()
    return t >= first && t <= last
  })
  return (
    <section className="panel">
      <h2>{d.service}: p95 latency and error rate</h2>
      <ResponsiveContainer width="100%" height={220}>
        <LineChart data={rows} margin={{ top: 5, right: 10, bottom: 0, left: -10 }}>
          <CartesianGrid strokeDasharray="3 3" opacity={0.3} />
          <XAxis dataKey="t" tickFormatter={time} minTickGap={40} {...axisProps} />
          <YAxis yAxisId="ms" {...axisProps} tickFormatter={(v: number) => (v < 10 ? v.toFixed(1) : `${Math.round(v)}`)} />
          <YAxis yAxisId="pct" orientation="right" {...axisProps} tickFormatter={(v: number) => `${v.toFixed(0)}%`} />
          <Tooltip {...tooltipProps} labelFormatter={(l) => windowLabel(String(l))}
            formatter={(v, name) => (typeof v === 'number' ? (String(name).startsWith('p95') ? `${Math.round(v)} ms` : `${v.toFixed(1)}%`) : v)} />
          <Legend {...legendProps} />
          {inside.length > 0 && (
            <ReferenceArea yAxisId="ms" x1={inside[0].t} x2={rows[rows.indexOf(inside[inside.length - 1]) + 1]?.t ?? inside[inside.length - 1].t} fill="var(--bad)" fillOpacity={0.12} />
          )}
          <ReferenceLine yAxisId="ms" y={500} stroke="var(--warn)" strokeDasharray="4 4" />
          <Line yAxisId="ms" dataKey="p95" name="p95 (ms)" stroke="#2563eb" dot={false} isAnimationActive={false} />
          <Line yAxisId="pct" dataKey="err" name="error rate (%)" stroke="#db2777" dot={false} isAnimationActive={false} />
        </LineChart>
      </ResponsiveContainer>
      <p className="note">Each point is one 30-second window. Shaded: the windows the detector judged unhealthy. Dashed line: the 500 ms p95 rule.</p>
    </section>
  )
}

function Stat({ label, value, sub, bad }: { label: string; value: ReactNode; sub?: string; bad?: boolean }) {
  return (
    <div className="stat">
      <div className={`stat-value ${bad ? 'bad' : ''}`}>{value}</div>
      {sub && <div className="stat-sub">{sub}</div>}
      <div className="stat-label">{label}</div>
    </div>
  )
}
