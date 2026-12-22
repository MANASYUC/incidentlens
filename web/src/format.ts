export const ms = (v: number | null | undefined) =>
  v === null || v === undefined ? '—' : v < 10 ? `${v.toFixed(1)} ms` : `${Math.round(v)} ms`

export const pct = (v: number | null | undefined) =>
  v === null || v === undefined ? '—' : `${(v * 100).toFixed(v > 0 && v < 0.01 ? 2 : 1)}%`

export const num = (v: number) => (v >= 100 ? Math.round(v).toString() : v.toFixed(1))

export const time = (iso: string) => new Date(iso).toLocaleTimeString()

export const ago = (d: Date | string | null | undefined) => {
  if (!d) return 'never'
  const s = Math.max(0, Math.round((Date.now() - new Date(d).getTime()) / 1000))
  if (s < 60) return `${s}s ago`
  if (s < 3600) return `${Math.round(s / 60)}m ago`
  return `${Math.round(s / 3600)}h ago`
}

export const shortId = (id: string) => id.slice(0, 8)

// windowLabel names a 30-second metric window by its start and end time.
export const windowLabel = (iso: string) => {
  const start = new Date(iso)
  const end = new Date(start.getTime() + 30_000)
  return `${start.toLocaleTimeString()} – ${end.toLocaleTimeString()} (30 s window)`
}
