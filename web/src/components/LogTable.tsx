import type { LogRow } from '../api/types'
import { time } from '../format'
import { errorName } from '../lib/trace'
import { href } from '../router'
import { StackTrace } from './Errors'

// Attributes that only repeat a column of the table.
const REPEATED = new Set(['service', 'service.name', 'level', 'severity', 'trace_id', 'span_id'])

export function LogTable({ logs, showTrace }: { logs: LogRow[]; showTrace?: boolean }) {
  if (logs.length === 0) return <p className="muted">No logs.</p>
  return (
    <table className="logs stack">
      <thead>
        <tr>
          <th>Time</th>
          <th>Service</th>
          <th>Level</th>
          <th>Message</th>
          {showTrace && <th>Trace</th>}
        </tr>
      </thead>
      <tbody>
        {logs.map((l) => {
          const extra = Object.entries(l.attributes ?? {}).filter(([k]) => !REPEATED.has(k))
          return (
            <tr key={l.id}>
              <td className="time">{time(l.recorded_at)}</td>
              <td>{l.service}</td>
              <td><span className={`pill level-${l.level}`}>{l.level}</span></td>
              <td className="wide">
                {l.message}
                {l.exception && l.exception.message !== l.message && <span className="exception">{errorName(l.exception)}</span>}
                {extra.length > 0 && (
                  <span className="attrs">
                    {extra.map(([k, v]) => (
                      <span key={k}>{k}={v}</span>
                    ))}
                  </span>
                )}
                {l.exception?.stacktrace && <StackTrace text={l.exception.stacktrace} />}
              </td>
              {showTrace && (
                <td>{l.trace_id && <a className="mono" href={href(`traces/${l.trace_id}`, { span: l.span_id ?? undefined })}>{l.trace_id.slice(0, 8)}</a>}</td>
              )}
            </tr>
          )
        })}
      </tbody>
    </table>
  )
}
