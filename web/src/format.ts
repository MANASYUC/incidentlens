export const ms = (v: number | null | undefined) => {
  if (v === null || v === undefined) return '—'
  if (v >= 1000) return `${(v / 1000).toFixed(v < 10_000 ? 2 : 1)} s`
  return v > 0 && v < 10 ? `${v.toFixed(1)} ms` : `${Math.round(v)} ms`
}

export const pct = (v: number | null | undefined) => {
  if (v === null || v === undefined) return '—'
  return `${Number((v * 100).toFixed(v < 0.01 ? 2 : 1))}%`
}

export const num = (v: number) =>
  v >= 100 ? Math.round(v).toLocaleString() : String(Number(v < 1 ? v.toPrecision(2) : v.toFixed(1)))

export const count = (n: number, one: string, many = `${one}s`) => `${n.toLocaleString()} ${n === 1 ? one : many}`

export const time = (at: string | number) => new Date(at).toLocaleTimeString()

// when adds the date to a time that is not from today.
export const when = (iso: string) => {
  const d = new Date(iso)
  if (d.toDateString() === new Date().toDateString()) return d.toLocaleTimeString([], { hour: 'numeric', minute: '2-digit' })
  return d.toLocaleString([], { month: 'short', day: 'numeric', hour: 'numeric', minute: '2-digit' })
}

export const ago = (d: Date | string | null | undefined) => {
  if (!d) return 'never'
  const s = Math.max(0, Math.round((Date.now() - new Date(d).getTime()) / 1000))
  if (s < 60) return `${s} s ago`
  if (s < 3600) return `${Math.round(s / 60)} min ago`
  if (s < 48 * 3600) return `${Math.round(s / 3600)} h ago`
  return `${Math.round(s / 86400)} days ago`
}

export const shortId = (id: string) => id.slice(0, 8)

// span names a stretch of time by its start and end.
export const span = (from: number, to: number) => `${time(from)} to ${time(to)}`
