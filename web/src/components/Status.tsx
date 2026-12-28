import type { ReactNode } from 'react'
import { ApiError } from '../api/client'
import type { PollState } from '../api/usePoll'
import { ago } from '../format'
import { RANGES, rangeWords } from '../lib/range'

// Freshness says how old the data on screen is. When the API is unreachable
// the last data stays, and this says clearly that it is stale.
export function Freshness({ state }: { state: PollState<unknown> }) {
  if (state.stale) {
    return (
      <span className="pill bad" role="status">
        Cannot reach the server, showing data from {ago(state.updatedAt)}
      </span>
    )
  }
  if (state.error || !state.updatedAt) return null // the page body says it
  return <span className="asof">as of {state.updatedAt.toLocaleTimeString()}</span>
}

export function Loadable<T>({ state, children, empty, emptyView, missing }: {
  state: PollState<T>
  children: (data: T) => ReactNode
  empty?: (data: T) => boolean
  // What to show when empty() is true; by default "nothing in this range".
  emptyView?: ReactNode
  // What to show when the API says there is no such thing.
  missing?: ReactNode
}) {
  if (state.data === undefined) {
    if (state.error instanceof ApiError && state.error.status === 404 && missing) return <div className="panel empty">{missing}</div>
    if (state.error) {
      return (
        <div className="panel error" role="alert">
          <p>Could not load this: {state.error.message}</p>
          <button onClick={state.refresh}>Try again</button>
        </div>
      )
    }
    return <div className="panel loading" role="status">Loading…</div>
  }
  if (empty?.(state.data)) return <>{emptyView ?? <div className="panel empty">Nothing was recorded in this time range.</div>}</>
  return <>{children(state.data)}</>
}

export function PageHeader({ title, state, sub, back, children }: {
  title: ReactNode
  state?: PollState<unknown>
  sub?: ReactNode
  back?: { to: string; label: string }
  children?: ReactNode
}) {
  return (
    <header className="page-header">
      <div>
        {back && <a className="back" href={back.to}>{back.label}</a>}
        <h1>{title}</h1>
        {sub && <p className="sub">{sub}</p>}
      </div>
      <div className="header-tools">
        {state && <Freshness state={state} />}
        {children}
      </div>
    </header>
  )
}

export function RangeSelect({ value, onChange }: { value: number; onChange: (m: number) => void }) {
  return (
    <select aria-label="Time range" value={value} onChange={(e) => onChange(Number(e.target.value))}>
      {RANGES.map((m) => (
        <option key={m} value={m}>
          {rangeWords(m).replace('last', 'Last')}
        </option>
      ))}
    </select>
  )
}
