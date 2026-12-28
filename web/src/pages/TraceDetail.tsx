import { Fragment, useState } from 'react'
import { apiGet } from '../api/client'
import type { Span, Trace } from '../api/types'
import { usePoll } from '../api/usePoll'
import { ErrorItem } from '../components/Errors'
import { LogTable } from '../components/LogTable'
import { Loadable, PageHeader } from '../components/Status'
import { count, ms, time, when } from '../format'
import { errorsIn, order, timeline } from '../lib/trace'
import { href, useRoute } from '../router'

export function TraceDetail({ traceId }: { traceId: string }) {
  const trace = usePoll((signal) => apiGet<Trace>(`/v1/traces/${traceId}`, undefined, signal), [traceId], 0)
  // ?span= preselects a span, so evidence links land on the cited call.
  const route = useRoute()
  const [selected, setSelected] = useState<string | undefined>(route.query.get('span') ?? undefined)
  const back = { to: href('traces'), label: 'All traces' }

  if (!trace.data) {
    return (
      <>
        <PageHeader title={`Trace ${traceId.slice(0, 8)}`} back={back} />
        <Loadable state={trace} missing="This trace is no longer stored. Traces are kept for 24 hours; incident reports are kept longer.">{() => null}</Loadable>
      </>
    )
  }
  const t = trace.data
  const rows = order(t.spans)
  const { total, place } = timeline(t.spans)
  const root = rows[0]?.span
  const sel = t.spans.find((s) => s.span_id === selected)
  const logs = sel ? t.logs.filter((l) => l.span_id === selected) : t.logs
  const errors = errorsIn(t.exceptions, sel?.span_id)
  const failed = t.spans.filter((s) => s.status === 'error').length
  return (
    <>
      <PageHeader
        back={back}
        title={root ? `${root.service} ${root.operation}` : `Trace ${traceId.slice(0, 8)}`}
        sub={
          <>
            {root && `${when(root.start_time)}, took ${ms(total)}. ${count(t.spans.length, 'span')}`}
            {failed > 0 && <>, <strong className="bad">{failed} failed</strong></>}. <span className="mono">{traceId}</span>
          </>
        }
      />
      {t.missing_parents.length > 0 && (
        <div className="panel warn">
          Part of this trace is missing: {count(t.missing_parents.length, 'span')} other spans refer to never arrived. What did arrive is shown.
        </div>
      )}
      <section className="panel">
        <div className="panel-head">
          <h2>Waterfall</h2>
          <ul className="legend">
            {(['server', 'client', 'internal'] as const).filter((k) => t.spans.some((s) => s.kind === k)).map((k) => (
              <li key={k}><i className={`wf-key ${k}`} /> {KIND[k]}</li>
            ))}
            {failed > 0 && <li><i className="wf-key bad" /> Failed</li>}
          </ul>
        </div>
        <div className="waterfall">
          <div className="wf-axis" aria-hidden="true">
            <span>{[0, 0.25, 0.5, 0.75, 1].map((f) => <i key={f} style={{ left: `${f * 100}%` }}>{f ? ms(total * f) : '0'}</i>)}</span>
          </div>
          {rows.map(({ span: s, depth }) => {
            const { left, width } = place(s)
            return (
              <button
                key={s.span_id}
                className={`wf-row ${selected === s.span_id ? 'selected' : ''}`}
                aria-pressed={selected === s.span_id}
                onClick={() => setSelected(selected === s.span_id ? undefined : s.span_id)}
              >
                <span className="wf-label" style={{ paddingLeft: Math.min(depth, 12) * 14 }}>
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
        {!sel && <p className="note">Select a row for its details and logs.</p>}
      </section>
      {sel && <SpanDetail s={sel} />}
      {errors.length > 0 && (
        <section className="panel">
          <h2>{sel ? 'Errors from this span' : 'Errors in this trace'}</h2>
          <ul className="errors">
            {errors.map((e) => (
              <ErrorItem key={e.id} e={e}>
                , at {time(e.recorded_at)}
                {!sel && e.span_id && <>. <button className="link" onClick={() => setSelected(e.span_id!)}>Show the span</button></>}
              </ErrorItem>
            ))}
          </ul>
        </section>
      )}
      <section className="panel">
        <div className="panel-head">
          <h2>{sel ? 'Logs from this span' : 'Logs in this trace'}</h2>
          {sel && <button onClick={() => setSelected(undefined)}>Show the whole trace's logs</button>}
        </div>
        <LogTable logs={logs} />
      </section>
    </>
  )
}

const KIND: Record<Span['kind'], string> = { server: 'Handling a request', client: 'Calling another service', internal: 'Own work' }

function SpanDetail({ s }: { s: Span }) {
  return (
    <section className="panel">
      <h2>{s.service} {s.operation}</h2>
      <dl className="kv">
        <dt>Doing</dt><dd>{KIND[s.kind]}{s.peer_service ? `, ${s.peer_service}` : ''}</dd>
        <dt>Result</dt><dd className={s.status === 'error' ? 'bad' : ''}>{s.status === 'error' ? 'failed' : 'ok'}{s.http_status ? ` (HTTP ${s.http_status})` : ''}{s.status_message ? `: ${s.status_message}` : ''}</dd>
        <dt>Took</dt><dd>{ms(s.duration_ms)}</dd>
        {s.version && <><dt>Version</dt><dd>{s.version}</dd></>}
        {Object.entries(s.attributes ?? {}).map(([k, v]) => (
          <Fragment key={k}><dt>{k}</dt><dd className="mono">{v}</dd></Fragment>
        ))}
        <dt>Span ID</dt><dd className="mono">{s.span_id}</dd>
      </dl>
    </section>
  )
}
