import type { MetricWindow } from '../api/types'

export const WINDOW_MS = 30_000

// How the detector judged one cell of a verdict strip.
//   none    no requests were recorded
//   low     requests, but too few to judge
//   pending recorded, not judged (yet)
export type CellState = 'healthy' | 'unhealthy' | 'low' | 'pending' | 'none'

export type Cell = {
  from: number
  to: number
  state: CellState
  requests: number
  errors: number
  reason?: string // the detector's words for the window that decided the state
}

const STATE: Record<string, CellState> = { healthy: 'healthy', unhealthy: 'unhealthy', insufficient: 'low' }
const RANK: CellState[] = ['none', 'pending', 'low', 'healthy', 'unhealthy']

const floor = (t: number, step: number) => Math.floor(t / step) * step

// settled is the stretch of time worth drawing for "the last n minutes": it
// leaves out the window being filled right now, whose numbers are too low,
// and any window the range cuts in two.
export function settled(now: number, minutes: number): { from: number; to: number } {
  const to = floor(now - 15_000, WINDOW_MS)
  return { from: Math.min(to - WINDOW_MS, floor(now - minutes * 60_000 + WINDOW_MS - 1, WINDOW_MS)), to }
}

// strip lays one service's windows out as evenly sized cells, oldest first.
// Long ranges put several windows in a cell; the cell then shows the worst of
// them, so a single bad window is never averaged away.
export function strip(windows: MetricWindow[], from: number, to: number, maxCells = 60): Cell[] {
  const start = floor(from, WINDOW_MS)
  const n = Math.max(1, Math.ceil((to - start) / WINDOW_MS))
  const step = WINDOW_MS * Math.ceil(n / maxCells)
  const cells: Cell[] = []
  for (let t = start; t < to; t += step) cells.push({ from: t, to: t + step, state: 'none', requests: 0, errors: 0 })
  for (const w of windows) {
    const cell = cells[Math.floor((Date.parse(w.window_start) - start) / step)]
    if (!cell) continue
    const state = w.verdict ? (STATE[w.verdict] ?? 'pending') : 'pending'
    cell.requests += w.request_count
    cell.errors += w.error_count
    if (RANK.indexOf(state) > RANK.indexOf(cell.state)) {
      cell.state = state
      cell.reason = w.verdict_reason ?? undefined
    }
  }
  return cells
}

// describe says in words what a strip shows, for screen readers.
export function describe(cells: Cell[]): string {
  const count = (s: CellState) => cells.filter((c) => c.state === s).length
  const parts = [
    [count('unhealthy'), 'unhealthy'],
    [count('healthy'), 'healthy'],
    [count('low'), 'with too few requests to judge'],
    [count('none'), 'without requests'],
  ] as const
  return parts.filter(([n]) => n > 0).map(([n, s]) => `${n} ${s}`).join(', ') || 'no data'
}

// rows turns windows into one chart row per 30 seconds, including the empty
// ones, so a line breaks where nothing was recorded instead of bridging it.
export type Row = { t: number } & Record<string, number | null>

export function rows(windows: MetricWindow[], from: number, to: number, value: (w: MetricWindow) => number | null): Row[] {
  const byTime = new Map<number, Row>()
  for (let t = floor(from, WINDOW_MS); t < to; t += WINDOW_MS) byTime.set(t, { t })
  for (const w of windows) {
    const row = byTime.get(Date.parse(w.window_start))
    if (row) row[w.service] = value(w)
  }
  return [...byTime.values()]
}

// ticks picks round clock times for a time axis.
export function ticks(from: number, to: number, max = 6): number[] {
  const minute = 60_000
  const step = [1, 2, 5, 10, 15, 30, 60, 120].map((m) => m * minute).find((s) => (to - from) / s <= max) ?? 240 * minute
  const out: number[] = []
  for (let t = Math.ceil(from / step) * step; t <= to; t += step) out.push(t)
  return out
}

// scale picks round values for a chart's vertical axis, from 0 to at least max.
export function scale(max: number, steps = 4): number[] {
  if (!(max > 0)) return [0, 1]
  const raw = max / steps
  const unit = 10 ** Math.floor(Math.log10(raw))
  const step = [1, 2, 2.5, 5, 10].map((m) => m * unit).find((s) => s >= raw)!
  const n = Math.ceil(max / step - 1e-9)
  return Array.from({ length: n + 1 }, (_, i) => Number((i * step).toPrecision(12)))
}
