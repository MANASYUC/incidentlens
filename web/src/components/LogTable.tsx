import type { Trace } from '../api/types'
import { time } from '../format'
import { href } from '../router'

export function LogTable({ logs, showTrace }: { logs: Trace['logs']; showTrace?: boolean }) {
  if (logs.length === 0) return <p className="muted">No logs.</p>
  return (
    <table className="logs">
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
        {logs.map((l) => (
          <tr key={l.event_id}>
            <td className="mono">{time(l.recorded_at)}</td>
            <td>{l.service}</td>
            <td><span className={`pill level-${l.level}`}>{l.level}</span></td>
            <td>
              {l.message}
              {l.attributes && (
                <span className="muted small"> {Object.entries(l.attributes).map(([k, v]) => `${k}=${v}`).join(' ')}</span>
              )}
            </td>
            {showTrace && (
              <td>{l.trace_id && <a className="mono" href={href(`traces/${l.trace_id}`)}>{l.trace_id.slice(0, 8)}</a>}</td>
            )}
          </tr>
        ))}
      </tbody>
    </table>
  )
}
