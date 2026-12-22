import { useState } from 'react'
import { apiGet } from '../api/client'
import type { TraceSummary } from '../api/types'
import { usePoll } from '../api/usePoll'
import { Loadable, PageHeader, RangeSelect } from '../components/Status'
import { ms, shortId, time } from '../format'
import { href, navigate } from '../router'
import { NoMatches, TextFilter } from '../components/Filters'

type Page = { traces: TraceSummary[]; next_cursor: string | null }

export function Traces({ minutes, setMinutes, query }: { minutes: number; setMinutes: (m: number) => void; query: URLSearchParams }) {
  const service = query.get('service') ?? ''
  const status = query.get('status') ?? ''
  const minDur = query.get('min_duration_ms') ?? ''
  const [cursors, setCursors] = useState<string[]>([])
  const cursor = cursors[cursors.length - 1]
  const page = usePoll(
    (signal) => apiGet<Page>('/v1/traces', { minutes, service, status, min_duration_ms: minDur, cursor, limit: 50 }, signal),
    [minutes, service, status, minDur, cursor],
    cursor ? 0 : 5000, // only the first page live-refreshes
  )
  const set = (k: string, v: string) => {
    setCursors([])
    const q = Object.fromEntries(query.entries())
    navigate('traces', { ...q, [k]: v || undefined })
  }

  return (
    <>
      <PageHeader title="Traces" state={page}>
        <TextFilter label="Service" placeholder="service" value={service} onCommit={(v) => set('service', v)} />
        <select aria-label="Status" value={status} onChange={(e) => set('status', e.target.value)}>
          <option value="">All</option>
          <option value="error">Errors only</option>
        </select>
        <TextFilter label="Minimum duration" placeholder="min ms" value={minDur} size={6} onCommit={(v) => set('min_duration_ms', v)} />
        <RangeSelect value={minutes} onChange={setMinutes} />
      </PageHeader>
      <Loadable state={page} empty={(p) => p.traces.length === 0}
        emptyView={service || status || minDur ? <NoMatches onClear={() => { setCursors([]); navigate('traces') }} /> : undefined}>
        {(p) => (
          <section className="panel">
            <table>
              <thead>
                <tr>
                  <th>Start</th>
                  <th>Trace</th>
                  <th>Root</th>
                  <th>Services</th>
                  <th className="num">Spans</th>
                  <th className="num">Duration</th>
                  <th>Status</th>
                </tr>
              </thead>
              <tbody>
                {p.traces.map((t) => (
                  <tr key={t.trace_id}>
                    <td>{time(t.start_time)}</td>
                    <td><a href={href(`traces/${t.trace_id}`)} className="mono">{shortId(t.trace_id)}</a></td>
                    <td>{t.root_service} <span className="muted">{t.root_operation}</span></td>
                    <td>{t.services.join(', ')}</td>
                    <td className="num">{t.span_count}</td>
                    <td className="num">{ms(t.duration_ms)}</td>
                    <td>
                      {t.has_error ? <span className="pill bad">error</span> : <span className="pill ok">ok</span>}
                      {!t.complete && <span className="pill warn" title="A span references a parent that was not received">incomplete</span>}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
            <div className="pager">
              <button disabled={cursors.length === 0} onClick={() => setCursors(cursors.slice(0, -1))}>Newer</button>
              <button disabled={!p.next_cursor} onClick={() => p.next_cursor && setCursors([...cursors, p.next_cursor])}>Older</button>
            </div>
          </section>
        )}
      </Loadable>
    </>
  )
}
