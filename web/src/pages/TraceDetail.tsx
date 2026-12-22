import { Fragment, useState } from 'react'
import { apiGet } from '../api/client'
import type { Trace } from '../api/types'
import { usePoll } from '../api/usePoll'
import { Loadable, PageHeader } from '../components/Status'
import { ms } from '../format'
import { LogTable } from '../components/LogTable'
import { order } from '../lib/trace'
import { href } from '../router'

export function TraceDetail({ traceId }: { traceId: string }) {
  const trace = usePoll((signal) => apiGet<Trace>(`/v1/traces/${traceId}`, undefined, signal), [traceId], 0)
  const [selected, setSelected] = useState<string>()

  return (
    <>
      <PageHeader title={`Trace ${traceId.slice(0, 12)}…`} state={trace}>
        <a href={href('traces')}>← All traces</a>
      </PageHeader>
      <Loadable state={trace}>
        {(t) => {
          const rows = order(t.spans)
          const t0 = Math.min(...t.spans.map((s) => Date.parse(s.start_time)))
          const t1 = Math.max(...t.spans.map((s) => Date.parse(s.end_time)))
          const total = Math.max(t1 - t0, 1)
          const sel = t.spans.find((s) => s.span_id === selected)
          const logs = selected ? t.logs.filter((l) => l.span_id === selected) : t.logs
          return (
            <>
              {t.missing_parents.length > 0 && (
                <div className="panel warn">
                  {t.missing_parents.length} span(s) reference a parent that was not received. The trace is shown with
                  what arrived.
                </div>
              )}
              <section className="panel">
                <h2>Waterfall <span className="muted small">{ms(total)} total · {t.spans.length} spans</span></h2>
                <div className="waterfall">
                  {rows.map(({ span: s, depth }) => {
                    // Date.parse keeps only milliseconds while duration_ms has
                    // microseconds, so clamp the bar to the track's right edge.
                    const left = Math.min(((Date.parse(s.start_time) - t0) / total) * 100, 99.6)
                    const width = Math.min(Math.max((s.duration_ms / total) * 100, 0.4), 100 - left)
                    return (
                      <button
                        key={s.span_id}
                        className={`wf-row ${selected === s.span_id ? 'selected' : ''}`}
                        onClick={() => setSelected(selected === s.span_id ? undefined : s.span_id)}
                      >
                        <span className="wf-label" style={{ paddingLeft: depth * 14 }}>
                          <strong>{s.service}</strong> {s.operation}
                        </span>
                        <span className="wf-track">
                          <span className={`wf-bar ${s.kind} ${s.status === 'error' ? 'bad' : ''}`} style={{ left: `${left}%`, width: `${width}%` }} />
                        </span>
                        <span className="wf-dur">{ms(s.duration_ms)}</span>
                      </button>
                    )
                  })}
                </div>
              </section>
              {sel && (
                <section className="panel">
                  <h2>Span {sel.span_id}</h2>
                  <dl className="kv">
                    <dt>Service</dt><dd>{sel.service}</dd>
                    <dt>Operation</dt><dd>{sel.operation}</dd>
                    <dt>Kind</dt><dd>{sel.kind}{sel.peer_service ? ` → ${sel.peer_service}` : ''}</dd>
                    <dt>Status</dt><dd className={sel.status === 'error' ? 'bad' : ''}>{sel.status}{sel.http_status ? ` (HTTP ${sel.http_status})` : ''}</dd>
                    <dt>Duration</dt><dd>{ms(sel.duration_ms)}</dd>
                    {Object.entries(sel.attributes ?? {}).map(([k, v]) => (
                      <Fragment key={k}><dt>{k}</dt><dd className="mono">{v}</dd></Fragment>
                    ))}
                  </dl>
                </section>
              )}
              <section className="panel">
                <h2>Logs {selected ? 'for selected span' : 'in this trace'} <span className="muted small">({logs.length})</span></h2>
                <LogTable logs={logs} />
              </section>
            </>
          )
        }}
      </Loadable>
    </>
  )
}

