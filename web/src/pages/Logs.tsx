import { useState } from 'react'
import { apiGet } from '../api/client'
import type { LogRow } from '../api/types'
import { usePoll } from '../api/usePoll'
import { Loadable, PageHeader, RangeSelect } from '../components/Status'
import { navigate } from '../router'
import { LogTable } from '../components/LogTable'
import { NoMatches, TextFilter } from '../components/Filters'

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
  const filtered = Boolean(service || level || q)
  const set = (k: string, v: string) => {
    setCursors([])
    navigate('logs', { ...Object.fromEntries(query.entries()), [k]: v || undefined })
  }

  return (
    <>
      <PageHeader title="Logs" state={page}>
        <TextFilter label="Service" placeholder="service" value={service} onCommit={(v) => set('service', v)} />
        <select aria-label="Minimum level" value={level} onChange={(e) => set('level', e.target.value)}>
          <option value="">Any level</option>
          <option value="info">info+</option>
          <option value="warn">warn+</option>
          <option value="error">error</option>
        </select>
        <TextFilter label="Search messages" placeholder="search messages" value={q} onCommit={(v) => set('q', v)} button="Search" />
        <RangeSelect value={minutes} onChange={setMinutes} />
      </PageHeader>
      <Loadable state={page} empty={(p) => p.logs.length === 0}
        emptyView={filtered ? <NoMatches onClear={() => { setCursors([]); navigate('logs') }} /> : undefined}>
        {(p) => (
          <section className="panel">
            <LogTable logs={p.logs} showTrace />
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
