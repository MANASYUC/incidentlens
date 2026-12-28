import { useState, type ReactNode } from 'react'
import { ApiError, apiGet, apiSend } from '../api/client'
import { useSession } from '../api/session'
import type { IncidentDetail as Detail, IncidentEvent, MetricWindow, Version } from '../api/types'
import { usePoll } from '../api/usePoll'
import { IncidentAlerts } from '../components/Alerts'
import { StatusPill } from '../components/Health'
import { Investigation } from '../components/Investigation'
import { ServiceHistory } from '../components/ServiceHistory'
import { AdminPrompt } from '../components/SignIn'
import { Loadable, PageHeader } from '../components/Status'
import { ms, pct, shortId, time, when } from '../format'
import { brief, duration, metricRange } from '../lib/incidents'
import { WINDOW_MS } from '../lib/strip'
import { href } from '../router'

export function IncidentDetail({ id }: { id: string }) {
  const inc = usePoll((signal) => apiGet<Detail>(`/v1/incidents/${encodeURIComponent(id)}`, undefined, signal), [id])
  const back = { to: href('incidents'), label: 'All incidents' }
  if (!inc.data) {
    return (
      <>
        <PageHeader title={`Incident #${id}`} back={back} />
        <Loadable state={inc} missing={`There is no incident #${id}.`}>{() => null}</Loadable>
      </>
    )
  }
  const d = inc.data
  return (
    <>
      <PageHeader
        back={back}
        state={d.status === 'resolved' ? undefined : inc}
        title={<>{d.title} <StatusPill status={d.status} /></>}
        sub={<Facts d={d} />}
      >
        {d.status !== 'resolved' && <CloseIncident d={d} onClosed={inc.refresh} />}
      </PageHeader>

      <Investigation id={d.incident_id} active={d.status !== 'resolved'} />
      <History d={d} />
      <Timeline events={d.events}>
        <IncidentAlerts id={d.incident_id} active={d.status !== 'resolved'} />
      </Timeline>
      <Related d={d} />
      <Samples d={d} />
    </>
  )
}

function Facts({ d }: { d: Detail }) {
  const lasted = d.resolved_at ? `Lasted ${duration(d)}, from ${when(d.opened_at)} to ${when(d.resolved_at)}` : `Open for ${duration(d)}, since ${when(d.opened_at)}`
  if (d.kind === 'silence') return <>{lasted}. The last requests before the silence came at about {when(d.last_window)}.</>
  const slow = (d.peak_p95_ms ?? 0) > d.rules.max_p95_ms
  return (
    <>
      {lasted}. At worst {pct(d.peak_error_rate)} of requests failed
      {d.peak_p95_ms != null && <> and the 95th percentile took {slow ? <strong>{ms(d.peak_p95_ms)}</strong> : ms(d.peak_p95_ms)}</>}.
    </>
  )
}

// CloseIncident ends an incident by hand. It is for services that were
// retired or renamed: one that is still failing just opens a new incident.
function CloseIncident({ d, onClosed }: { d: Detail; onClosed: () => void }) {
  const { session } = useSession()
  const [step, setStep] = useState<'idle' | 'ask' | 'busy' | 'admin'>('idle')
  const [error, setError] = useState<string>()
  const close = async () => {
    setStep('busy')
    setError(undefined)
    try {
      await apiSend('POST', `/v1/incidents/${d.incident_id}/close`)
      onClosed()
    } catch (e) {
      if (e instanceof ApiError && (e.status === 401 || e.status === 403)) return setStep('admin')
      setError(e instanceof Error ? e.message : String(e))
      setStep('ask')
    }
  }
  if (session?.role === 'viewer' && step === 'idle') return null
  if (step === 'idle') return <button onClick={() => setStep('ask')}>Close incident</button>
  if (step === 'admin') return <AdminPrompt action="close this incident" onDone={() => setStep('ask')} />
  return (
    <div className="confirm" role="group" aria-label="Close incident">
      <p>Close it now? If {d.service} is still failing, a new incident opens within a minute.</p>
      {error && <p className="bad" role="alert">Could not close it: {error}</p>}
      <button className="danger" onClick={close} disabled={step === 'busy'}>{step === 'busy' ? 'Closing…' : 'Close incident'}</button>
      <button onClick={() => setStep('idle')} disabled={step === 'busy'}>Keep it open</button>
    </div>
  )
}

function History({ d }: { d: Detail }) {
  const range = metricRange(d)
  const m = usePoll(
    (signal) => apiGet<{ windows: MetricWindow[] }>('/v1/metrics', { service: d.service, ...range }, signal),
    [d.service, d.first_window, d.resolved_at],
    d.resolved_at ? 0 : 10000,
  )
  const versions = usePoll((signal) => apiGet<{ versions: Version[] }>(`/v1/services/${encodeURIComponent(d.service)}/versions`, undefined, signal), [d.service], 0)
  const quiet = Date.parse(d.last_window) + WINDOW_MS
  // Unhealthy windows, or for a silent service the stretch without any.
  const shade = (windows: MetricWindow[]) => d.kind === 'silence'
    ? { from: quiet, to: Math.min(Date.parse(range.to), ...windows.map((w) => Date.parse(w.window_start)).filter((t) => t >= quiet)) }
    : { from: Date.parse(d.first_window), to: quiet }
  return (
    <section className="panel">
      <div className="panel-head">
        <h2>What {d.service} went through</h2>
        <span className="links"><a href={href(`services/${encodeURIComponent(d.service)}`)}>{d.service} now</a></span>
      </div>
      <Loadable state={m}>
        {(x) =>
          x.windows.length === 0 ? (
            <p className="muted">These measurements have expired.</p>
          ) : (
            <ServiceHistory service={d.service} windows={x.windows} from={Date.parse(range.from)} to={Date.parse(range.to)}
              limits={{ errorRate: d.rules.max_error_rate, p95: d.rules.max_p95_ms }}
              versions={versions.data?.versions} shade={shade(x.windows)} />
          )
        }
      </Loadable>
    </section>
  )
}

const EVENT: Record<IncidentEvent['kind'], string> = {
  opened: 'bad', unhealthy: 'bad', silent: 'bad', reopened: 'bad', recovering: 'warn', resolved: 'ok', closed: 'muted',
}

function Timeline({ events, children }: { events: IncidentEvent[]; children: ReactNode }) {
  const [all, setAll] = useState(false)
  const rows = all ? events.map((event) => ({ event })) : brief(events)
  return (
    <section className="panel">
      <h2>Timeline</h2>
      <table className="stack">
        <thead>
          <tr>
            <th>Time</th>
            <th>Event</th>
            <th>What the detector saw</th>
            <th className="num">Requests</th>
            <th className="num">Failed</th>
            <th className="num">p95</th>
          </tr>
        </thead>
        <tbody>
          {rows.map((r, i) =>
            'event' in r ? (
              <EventRow key={i} e={r.event} />
            ) : (
              <tr key={i}>
                <td colSpan={6}>
                  <button className="link" onClick={() => setAll(true)}>Show {r.hidden.length} more like this</button>
                </td>
              </tr>
            ),
          )}
        </tbody>
      </table>
      {children}
    </section>
  )
}

function EventRow({ e }: { e: IncidentEvent }) {
  return (
    <tr>
      <td className="time">{time(e.recorded_at)}</td>
      <td><span className={`pill ${EVENT[e.kind] ?? 'muted'}`}>{e.kind}</span></td>
      <td className="wide">{e.message}</td>
      <td className="num" data-label="Requests">{e.request_count?.toLocaleString() ?? '—'}</td>
      <td className="num" data-label="Failed">{pct(e.error_rate)}</td>
      <td className="num" data-label="p95">{ms(e.p95_ms)}</td>
    </tr>
  )
}

function Related({ d }: { d: Detail }) {
  if (d.related.length === 0) return null
  return (
    <section className="panel">
      <h2>Other incidents in the same requests</h2>
      <ul className="rows">
        {d.related.map((r) => (
          <li key={r.incident_id}>
            <a href={href(`incidents/${r.incident_id}`)}>{r.title}</a> <StatusPill status={r.status} />
            <span className="muted">{r.shared_traces.toLocaleString()} shared traces</span>
            <a href={href(`traces/${r.sample_trace_id}`)}>Example</a>
          </li>
        ))}
      </ul>
      <p className="note">Sharing requests means the services are connected. It does not say which one caused the other.</p>
    </section>
  )
}

function Samples({ d }: { d: Detail }) {
  if (d.sample_traces.length === 0) {
    return d.kind === 'silence' ? null : (
      <section className="panel">
        <h2>Example requests</h2>
        <p className="muted">The requests from this time have expired. The report above was saved when the incident ended.</p>
      </section>
    )
  }
  return (
    <section className="panel">
      <h2>Example requests</h2>
      <table className="stack">
        <thead>
          <tr>
            <th>Time</th>
            <th>Request</th>
            <th>Result</th>
            <th className="num">Took</th>
            <th>Trace</th>
          </tr>
        </thead>
        <tbody>
          {[...d.sample_traces].sort((a, b) => a.start_time.localeCompare(b.start_time)).map((t) => (
            <tr key={t.trace_id}>
              <td className="time">{time(t.start_time)}</td>
              <td className="wide">{t.operation}</td>
              <td><span className={`pill ${t.status === 'error' ? 'bad' : 'ok'}`}>{t.http_status ?? (t.status === 'error' ? 'failed' : 'ok')}</span></td>
              <td className="num" data-label="Took">{ms(t.duration_ms)}</td>
              <td className="mono"><a href={href(`traces/${t.trace_id}`)}>{shortId(t.trace_id)}</a></td>
            </tr>
          ))}
        </tbody>
      </table>
    </section>
  )
}
