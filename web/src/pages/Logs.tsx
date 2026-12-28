import { useState } from 'react'
import { apiGet } from '../api/client'
import type { LogRow } from '../api/types'
import { usePoll } from '../api/usePoll'
import { NoMatches, Pager, ServiceFilter, TextFilter } from '../components/Filters'
import { LogTable } from '../components/LogTable'
import { Loadable, PageHeader, RangeSelect } from '../components/Status'
import { navigate } from '../router'

type Page = { logs: LogRow[]; next_cursor: string | null }

export function Logs({ minutes, setMinutes, query }: { minutes: number; setMinutes: (m: number) => void; query: URLSearchParams }) {
  const service = query.get('service') ?? ''
  const level = query.get('level') ?? ''
  const q = query.get('q') ?? ''
  const [cursors, setCursors] = useState<string[]>([])
  const cursor = cursors[cursors.length - 1]
  const page = usePoll(
    (signal) => apiGet<Page>('/v1/logs', { minutes, service, level, q, cursor, limit: 100 }, signal),
    [minutes, service, level, q, cursor],
    cursor ? 0 : 5000,
  )
  const set = (k: string, v: string) => {
    setCursors([])
    navigate('logs', { ...Object.fromEntries(query.entries()), [k]: v || undefined })
  }
  const clear = () => {
    setCursors([])
    navigate('logs')
  }

  return (
    <>
      <PageHeader title="Logs" state={page} />
      <div className="filters">
        <ServiceFilter value={service} onCommit={(v) => set('service', v)} />
        <select aria-label="Minimum level" value={level} onChange={(e) => set('level', e.target.value)}>
          <option value="">Any level</option>
          <option value="info">Info and above</option>
          <option value="warn">Warnings and errors</option>
          <option value="error">Errors only</option>
        </select>
        <TextFilter label="Search messages" placeholder="Search messages" value={q} onCommit={(v) => set('q', v)} button="Search" />
        <RangeSelect value={minutes} onChange={(m) => { setCursors([]); setMinutes(m) }} />
      </div>
      <Loadable state={page} empty={(p) => p.logs.length === 0} emptyView={service || level || q ? <NoMatches onClear={clear} /> : undefined}>
        {(p) => (
          <section className="panel">
            <LogTable logs={p.logs} showTrace />
            <Pager cursors={cursors} next={p.next_cursor} onChange={setCursors} />
          </section>
        )}
      </Loadable>
    </>
  )
}
