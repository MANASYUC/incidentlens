import type { ReactNode } from 'react'
import { ago } from '../format'
import type { PollState } from '../api/usePoll'

// Freshness shows where data came from and how old it is. When the API is
// unreachable we keep the last data on screen but say clearly that it is stale.
export function Freshness({ state }: { state: PollState<unknown> }) {
  if (state.stale) {
    return (
      <span className="pill bad" role="status">
        API unreachable: showing data from {ago(state.updatedAt)}
      </span>
    )
  }
  if (state.error) return <span className="pill bad">Error: {state.error.message}</span>
  if (!state.updatedAt) return <span className="pill">Loading…</span>
  return <span className="pill muted">Updated {ago(state.updatedAt)}</span>
}

export function Loadable<T>({ state, children, empty, emptyView }: {
  state: PollState<T>
  children: (data: T) => ReactNode
  empty?: (data: T) => boolean
  // What to show when empty() is true; by default "no data yet".
  emptyView?: ReactNode
}) {
  if (state.data === undefined) {
    if (state.error) return <div className="panel error">Could not load: {state.error.message}</div>
    return <div className="panel muted">Loading…</div>
  }
  if (empty?.(state.data)) return <>{emptyView ?? <div className="panel muted">No data in this time range yet.</div>}</>
  return <>{children(state.data)}</>
}

export function PageHeader({ title, state, children }: { title: string; state?: PollState<unknown>; children?: ReactNode }) {
  return (
    <header className="page-header">
      <h1>{title}</h1>
      <div className="header-tools">
        {children}
        {state && <Freshness state={state} />}
      </div>
    </header>
  )
}

export function RangeSelect({ value, onChange }: { value: number; onChange: (m: number) => void }) {
  return (
    <select aria-label="Time range" value={value} onChange={(e) => onChange(Number(e.target.value))}>
      {[5, 15, 60, 180, 360].map((m) => (
        <option key={m} value={m}>
          Last {m < 60 ? `${m} min` : `${m / 60} h`}
        </option>
      ))}
    </select>
  )
}
