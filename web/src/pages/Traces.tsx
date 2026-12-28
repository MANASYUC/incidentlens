import { useState } from 'react'
import { apiGet } from '../api/client'
import type { TraceSummary } from '../api/types'
import { usePoll } from '../api/usePoll'
import { NoMatches, Pager, ServiceFilter, TextFilter } from '../components/Filters'
import { Loadable, PageHeader, RangeSelect } from '../components/Status'
import { ms, shortId, time } from '../format'
import { href, navigate } from '../router'

// A trace this young may still be on its way, so nothing is missing yet.
const arriving = (t: TraceSummary) => Date.now() - Date.parse(t.start_time) < 20_000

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
    navigate('traces', { ...Object.fromEntries(query.entries()), [k]: v || undefined })
  }
  const clear = () => {
    setCursors([])
    navigate('traces')
  }

  return (
    <>
      <PageHeader title="Traces" state={page} sub="Each trace is one request and every call it caused." />
      <div className="filters">
        <ServiceFilter value={service} onCommit={(v) => set('service', v)} />
        <select aria-label="Status" value={status} onChange={(e) => set('status', e.target.value)}>
          <option value="">Any result</option>
          <option value="error">Failed only</option>
        </select>
        <TextFilter label="Minimum duration" placeholder="Slower than (ms)" value={minDur} size={14} onCommit={(v) => set('min_duration_ms', v)} />
        <RangeSelect value={minutes} onChange={(m) => { setCursors([]); setMinutes(m) }} />
      </div>
      <Loadable state={page} empty={(p) => p.traces.length === 0} emptyView={service || status || minDur ? <NoMatches onClear={clear} /> : undefined}>
        {(p) => (
          <section className="panel">
            <table className="stack">
              <thead>
                <tr>
                  <th>Started</th>
                  <th>Request</th>
                  <th>Result</th>
                  <th className="num">Took</th>
                  <th>Services</th>
                  <th className="num">Spans</th>
                  <th>Trace</th>
                </tr>
              </thead>
              <tbody>
                {p.traces.map((t) => (
                  <tr key={t.trace_id}>
                    <td className="time">{time(t.start_time)}</td>
                    <td className="wide"><a href={href(`traces/${t.trace_id}`)}><strong>{t.root_service}</strong> {t.root_operation}</a></td>
                    <td>
                      {t.has_error ? <span className="pill bad">failed</span> : <span className="pill ok">ok</span>}
                      {!t.complete && !arriving(t) && <span className="pill warn" title="A span refers to a parent that has not arrived">incomplete</span>}
                    </td>
                    <td className="num" data-label="Took">{ms(t.duration_ms)}</td>
                    <td data-label="Services">{t.services.join(', ')}</td>
                    <td className="num" data-label="Spans">{t.span_count}</td>
                    <td><a href={href(`traces/${t.trace_id}`)} className="mono">{shortId(t.trace_id)}</a></td>
                  </tr>
                ))}
              </tbody>
            </table>
            <Pager cursors={cursors} next={p.next_cursor} onChange={setCursors} />
          </section>
        )}
      </Loadable>
    </>
  )
}
