import type { Incident, IncidentEvent } from '../api/types'

// duration is how long an incident has lasted: until resolved, or until now.
export function duration(i: Pick<Incident, 'opened_at' | 'resolved_at'>, now = Date.now()): string {
  const end = i.resolved_at ? new Date(i.resolved_at).getTime() : now
  const s = Math.max(0, Math.round((end - new Date(i.opened_at).getTime()) / 1000))
  if (s < 60) return `${s}s`
  const m = Math.floor(s / 60)
  if (m < 60) return `${m}m ${s % 60}s`
  return `${Math.floor(m / 60)}h ${m % 60}m`
}

// metricRange is the window of metrics to chart around an incident: from
// 5 minutes before it started to 5 minutes after it ended (or now), clamped
// to the API's 6-hour limit.
export function metricRange(i: Pick<Incident, 'first_window' | 'last_window' | 'resolved_at'>, now = Date.now()) {
  const pad = 5 * 60_000
  const last = Math.floor((now - 15_000) / 30_000) * 30_000 // the newest complete window
  const to = Math.min(last, (i.resolved_at ? new Date(i.resolved_at).getTime() : now) + pad)
  const from = Math.max(new Date(i.first_window).getTime() - pad, to - 6 * 3600_000)
  return { from: new Date(from).toISOString().replace(/\.\d+Z$/, 'Z'), to: new Date(to).toISOString().replace(/\.\d+Z$/, 'Z') }
}

export type TimelineRow = { event: IncidentEvent } | { hidden: IncidentEvent[] }

// brief shortens a long run of the same event to its first and last, with
// the ones between kept for whoever wants them. An hour-long incident has a
// hundred "still unhealthy" events that say nothing new.
export function brief(events: IncidentEvent[]): TimelineRow[] {
  const out: TimelineRow[] = []
  for (let i = 0; i < events.length; ) {
    let end = i
    while (end < events.length && events[end].kind === events[i].kind) end++
    const run = events.slice(i, end)
    if (run.length > 4) out.push({ event: run[0] }, { hidden: run.slice(1, -1) }, { event: run[run.length - 1] })
    else out.push(...run.map((event) => ({ event })))
    i = end
  }
  return out
}
