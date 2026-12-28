import { useEffect, useId, useState } from 'react'
import { apiGet } from '../api/client'
import type { ServicesResponse } from '../api/types'
import { usePoll } from '../api/usePoll'

// TextFilter keeps what the user types in local state and writes it to the
// URL after a short pause (or at once on Enter / Search). Binding the input
// straight to the URL lost characters: each keystroke changed the hash, and
// the input re-rendered from a URL that lagged behind fast typing.
export function TextFilter({ label, value, onCommit, placeholder, size, button, options, delay = 400 }: {
  label: string
  value: string
  onCommit: (v: string) => void
  placeholder?: string
  size?: number
  button?: string
  options?: string[] // suggestions while typing
  delay?: number
}) {
  const [draft, setDraft] = useState(value)
  const [seen, setSeen] = useState(value)
  const [committed, setCommitted] = useState(value)
  // The URL changed: adopt it, unless it is just our own commit catching up.
  if (value !== seen) {
    setSeen(value)
    if (value !== committed) {
      setDraft(value)
      setCommitted(value)
    }
  }
  const commit = (v: string) => {
    const t = v.trim()
    setCommitted(t)
    if (t !== value) onCommit(t)
  }
  const list = useId()
  useEffect(() => {
    if (draft.trim() === committed) return
    const id = window.setTimeout(() => commit(draft), delay)
    return () => window.clearTimeout(id)
  })
  return (
    <form className="filter" onSubmit={(e) => { e.preventDefault(); commit(draft) }}>
      <input aria-label={label} placeholder={placeholder} value={draft} size={size} list={options ? list : undefined}
        onChange={(e) => setDraft(e.target.value)} />
      {options && <datalist id={list}>{options.map((o) => <option key={o} value={o} />)}</datalist>}
      {button && <button type="submit">{button}</button>}
    </form>
  )
}

export function ServiceFilter({ value, onCommit }: { value: string; onCommit: (v: string) => void }) {
  const services = usePoll((signal) => apiGet<ServicesResponse>('/v1/services', { minutes: 360 }, signal), [], 0)
  return (
    <TextFilter label="Service" placeholder="Any service" value={value} onCommit={onCommit} size={16}
      options={services.data?.services.map((s) => s.name) ?? []} />
  )
}

export function Pager({ cursors, next, onChange }: { cursors: string[]; next: string | null; onChange: (c: string[]) => void }) {
  if (cursors.length === 0 && !next) return null
  return (
    <div className="pager">
      <button disabled={cursors.length === 0} onClick={() => onChange(cursors.slice(0, -1))}>Newer</button>
      <button disabled={!next} onClick={() => next && onChange([...cursors, next])}>Older</button>
    </div>
  )
}

// NoMatches replaces "no data yet" when filters are what excluded the rows.
export function NoMatches({ onClear }: { onClear: () => void }) {
  return (
    <div className="panel empty">
      No matches for these filters in this time range.{' '}
      <button type="button" onClick={onClear}>Clear filters</button>
    </div>
  )
}
