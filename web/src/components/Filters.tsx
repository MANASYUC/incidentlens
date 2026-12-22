import { useEffect, useState } from 'react'

// TextFilter keeps what the user types in local state and writes it to the
// URL after a short pause (or at once on Enter / Search). Binding the input
// straight to the URL lost characters: each keystroke changed the hash, and
// the input re-rendered from a URL that lagged behind fast typing.
export function TextFilter({ label, value, onCommit, placeholder, size, button, delay = 400 }: {
  label: string
  value: string
  onCommit: (v: string) => void
  placeholder?: string
  size?: number
  button?: string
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
  useEffect(() => {
    if (draft.trim() === committed) return
    const id = window.setTimeout(() => commit(draft), delay)
    return () => window.clearTimeout(id)
  })
  return (
    <form className="filter" role="search" onSubmit={(e) => { e.preventDefault(); commit(draft) }}>
      <input aria-label={label} placeholder={placeholder} value={draft} size={size} onChange={(e) => setDraft(e.target.value)} />
      {button && <button type="submit">{button}</button>}
    </form>
  )
}

// NoMatches replaces "no data yet" when filters are what excluded the rows.
export function NoMatches({ onClear }: { onClear: () => void }) {
  return (
    <div className="panel muted empty">
      No matches for these filters in this time range.{' '}
      <button type="button" onClick={onClear}>Clear filters</button>
    </div>
  )
}
