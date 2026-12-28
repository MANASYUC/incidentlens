import { useState, type KeyboardEvent, type PointerEvent } from 'react'
import { count, span } from '../format'
import { describe, type Cell, type CellState } from '../lib/strip'

const STATE: Record<CellState, string> = {
  healthy: 'Healthy',
  unhealthy: 'Unhealthy',
  low: 'Too few requests to judge',
  pending: 'Not judged yet',
  none: 'No requests',
}

// Strip draws what the detector decided, window by window: healthy windows
// form a low line and an unhealthy one stands up out of it.
export function Strip({ cells, name, large }: { cells: Cell[]; name: string; large?: boolean }) {
  const [at, setAt] = useState<number>()
  const last = cells.length - 1
  const cell = at === undefined ? undefined : cells[Math.min(at, last)]
  const point = (e: PointerEvent<HTMLElement>) => {
    const box = e.currentTarget.getBoundingClientRect()
    setAt(Math.max(0, Math.min(last, Math.floor(((e.clientX - box.left) / box.width) * cells.length))))
  }
  const step = (e: KeyboardEvent) => {
    const d = e.key === 'ArrowLeft' ? -1 : e.key === 'ArrowRight' ? 1 : 0
    if (!d) return
    e.preventDefault()
    setAt((i) => Math.max(0, Math.min(last, (i ?? last) + d)))
  }
  return (
    <div
      className={`strip ${large ? 'large' : ''}`}
      role="img"
      aria-label={`${name}: ${describe(cells)}${cell ? `. ${span(cell.from, cell.to)}: ${STATE[cell.state]}` : ''}`}
      tabIndex={large ? 0 : undefined}
      onPointerMove={point}
      onPointerDown={point}
      onPointerLeave={() => setAt(undefined)}
      onKeyDown={large ? step : undefined}
      onFocus={large ? () => setAt((i) => i ?? last) : undefined}
      onBlur={() => setAt(undefined)}
    >
      {cells.map((c, i) => (
        <span key={c.from} className={`cell ${c.state} ${i === at ? 'at' : ''}`} />
      ))}
      {cell && at !== undefined && (
        <div className="tip" style={at > last / 2 ? { right: `${(1 - (at + 1) / cells.length) * 100}%` } : { left: `${(at / cells.length) * 100}%` }}>
          <strong>{STATE[cell.state]}</strong>
          <span>{span(cell.from, cell.to)}</span>
          {cell.requests > 0 && (
            <span>
              {count(cell.requests, 'request')}
              {cell.errors > 0 && `, ${cell.errors.toLocaleString()} failed`}
            </span>
          )}
          {cell.reason && cell.state !== 'healthy' && <span>{cell.reason}</span>}
        </div>
      )}
    </div>
  )
}

export function StripKey() {
  return (
    <ul className="strip-key" aria-label="What the bars mean">
      <li><span className="cell healthy" /> Healthy</li>
      <li><span className="cell unhealthy" /> Unhealthy</li>
      <li><span className="cell low" /> Too few requests to judge</li>
      <li><span className="cell none" /> No requests</li>
    </ul>
  )
}
