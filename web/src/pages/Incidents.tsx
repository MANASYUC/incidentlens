import { apiGet } from '../api/client'
import type { Incident, IncidentsResponse, Rules } from '../api/types'
import { useSession } from '../api/session'
import { usePoll } from '../api/usePoll'
import { AlertSettings } from '../components/Alerts'
import { StatusPill } from '../components/Health'
import { Loadable, PageHeader } from '../components/Status'
import { ms, pct, when } from '../format'
import { duration } from '../lib/incidents'
import { href, navigate } from '../router'

const SHOWN = ['active', 'resolved']

export function Incidents({ query }: { query: URLSearchParams }) {
  const { session } = useSession()
  const asked = query.get('status') ?? ''
  const status = SHOWN.includes(asked) ? asked : ''
  const list = usePoll((signal) => apiGet<IncidentsResponse>('/v1/incidents', { status, limit: 100 }, signal), [status])
  return (
    <>
      <PageHeader title="Incidents" state={list}>
        <select aria-label="Status" value={status} onChange={(e) => navigate('incidents', { status: e.target.value })}>
          <option value="">All incidents</option>
          <option value="active">Active</option>
          <option value="resolved">Resolved</option>
        </select>
      </PageHeader>
      <Loadable state={list}>
        {(d) => (
          <>
            {d.incidents.length === 0 ? (
              <div className="panel empty">
                {status === 'active' ? 'Nothing is wrong right now.' : 'No incidents recorded.'}
                {session?.demo && <> To see one, start a failure on the <a href={href('demo')}>Demo controls</a> page.</>}
              </div>
            ) : (
              <section className="panel"><List incidents={d.incidents} rules={d.rules} /></section>
            )}
            <AlertSettings />
            <HowTheyOpen r={d.rules} />
          </>
        )}
      </Loadable>
    </>
  )
}

function List({ incidents, rules }: { incidents: Incident[]; rules: Rules }) {
  return (
    <table className="stack">
      <thead>
        <tr>
          <th>Incident</th>
          <th>Status</th>
          <th>Opened</th>
          <th className="num">Lasted</th>
          <th className="num">Worst error rate</th>
          <th className="num">Worst p95</th>
        </tr>
      </thead>
      <tbody>
        {incidents.map((i) => (
          <tr key={i.incident_id}>
            <td className="name"><a href={href(`incidents/${i.incident_id}`)}>{i.title}</a> <span className="muted">#{i.incident_id}</span></td>
            <td><StatusPill status={i.status} /></td>
            <td title={new Date(i.opened_at).toLocaleString()}>{when(i.opened_at)}</td>
            <td className="num" data-label="Lasted">{duration(i)}</td>
            <td className={`num ${i.peak_error_rate > rules.max_error_rate ? 'bad' : ''}`} data-label="Worst error rate">{i.kind === 'silence' ? '—' : pct(i.peak_error_rate)}</td>
            <td className={`num ${(i.peak_p95_ms ?? 0) > rules.max_p95_ms ? 'bad' : ''}`} data-label="Worst p95">{i.kind === 'silence' ? '—' : ms(i.peak_p95_ms)}</td>
          </tr>
        ))}
      </tbody>
    </table>
  )
}

function HowTheyOpen({ r }: { r: Rules }) {
  return (
    <details className="explain">
      <summary>When does an incident open?</summary>
      <p>
        Each service is judged every {r.window_seconds} seconds. An incident opens after {r.open_after} bad results in a row: more than{' '}
        {pct(r.max_error_rate)} of requests failed, or the 95th percentile took longer than {ms(r.max_p95_ms)}. At least {r.min_bad} requests
        have to be bad, so one unlucky request is never an incident. It ends after {r.resolve_after} good results in a row.
      </p>
      <p>A service that had steady traffic and then stops reporting also gets one.</p>
    </details>
  )
}
