import type { Alert, AlertPlace } from '../api/types'
import { when } from '../format'
import type { Tone } from './status'

export const placeName = (p: AlertPlace) => ({ slack: 'Slack', discord: 'Discord', webhook: p.host })[p.kind] ?? p.host

const NEWS: Record<Alert['kind'], string> = {
  opened: 'that it opened', resolved: 'that it was resolved', closed: 'that it was closed', test: 'about a test',
}

// status says in one line what became of an alert.
export function status(a: Alert): { tone: Tone; text: string } {
  const what = `${placeName(a.target)} ${NEWS[a.kind]}`
  if (a.state === 'sent') return { tone: 'good', text: `Told ${what}, ${when(a.sent_at ?? a.created_at)}` }
  if (a.state === 'failed') return { tone: 'bad', text: `Could not tell ${what}: ${a.error}` }
  if (a.error) return { tone: 'warn', text: `Could not tell ${what} yet: ${a.error}. Trying again` }
  return { tone: 'muted', text: `Telling ${what}` }
}

// undelivered lists the places where the latest alert was given up on. The
// list comes newest first.
export function undelivered(alerts: Alert[]): Alert[] {
  const latest = new Map<string, Alert>()
  for (const a of alerts) {
    const key = `${a.target.kind} ${a.target.host}`
    if (a.state !== 'pending' && !latest.has(key)) latest.set(key, a)
  }
  return [...latest.values()].filter((a) => a.state === 'failed')
}
