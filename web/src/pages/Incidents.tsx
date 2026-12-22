import { useState } from 'react'
import { apiGet } from '../api/client'
import type { Incident } from '../api/types'
import { usePoll } from '../api/usePoll'
import { StatusPill } from '../components/Health'
import { Loadable, PageHeader } from '../components/Status'
import { ago, ms, pct } from '../format'
import { href } from '../router'
import { duration } from '../lib/incidents'

export function Incidents() {
  const [status, setStatus] = useState('')
  const list = usePoll(
    (signal) => apiGet<{ incidents: Incident[] }>('/v1/incidents', { status, limit: 100 }, signal),
    [status],
  )
  return (
    <>
      <PageHeader title="Incidents" state={list}>
        <select aria-label="Status" value={status} onChange={(e) => setStatus(e.target.value)}>
          <option value="">All</option>
          <option value="active">Active</option>
          <option value="resolved">Resolved</option>
        </select>
      </PageHeader>
      <Loadable state={list}>
        {(d) =>
          d.incidents.length === 0 ? (
            <div className="panel muted">
              No incidents{status ? ` (${status})` : ''}. An incident opens after 2 consecutive 30-second windows break a rule
              (error rate over 5% or p95 over 500 ms, with at least 10 requests). Try a scenario on the{' '}
              <a href={href('demo')}>Demo controls</a> page.
            </div>
          ) : (
            <section className="panel">
              <table>
                <thead>
                  <tr>
                    <th>Incident</th>
                    <th>Status</th>
                    <th>Opened</th>
                    <th>Duration</th>
                    <th className="num">Peak error rate</th>
                    <th className="num">Peak p95</th>
                  </tr>
                </thead>
                <tbody>
                  {d.incidents.map((i) => (
                    <tr key={i.incident_id}>
                      <td>
                        <a href={href(`incidents/${i.incident_id}`)}>
                          <strong>#{i.incident_id}</strong> {i.title}
                        </a>
                      </td>
                      <td>
                        <StatusPill status={i.status} />
                      </td>
                      <td title={new Date(i.opened_at).toLocaleString()}>{ago(i.opened_at)}</td>
                      <td>{duration(i)}</td>
                      <td className={`num ${i.peak_error_rate > 0.05 ? 'bad' : ''}`}>{pct(i.peak_error_rate)}</td>
                      <td className={`num ${(i.peak_p95_ms ?? 0) > 500 ? 'bad' : ''}`}>{ms(i.peak_p95_ms)}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </section>
          )
        }
      </Loadable>
    </>
  )
}
