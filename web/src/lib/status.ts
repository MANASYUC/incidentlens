import type { Health, Incident, ServiceSummary } from '../api/types'
import { ago } from '../format'

export type Tone = 'good' | 'bad' | 'warn' | 'muted'
export type Headline = { tone: Tone; title: string; detail?: string }

// The detector's words for a service's health, and why in short.
export const HEALTH: Record<Health, { label: string; tone: Tone; hint: string }> = {
  healthy: { label: 'Healthy', tone: 'good', hint: 'within limits' },
  degraded: { label: 'Degraded', tone: 'bad', hint: 'over a limit' },
  low_traffic: { label: 'Low traffic', tone: 'muted', hint: 'too few requests to judge' },
  no_data: { label: 'No data', tone: 'warn', hint: 'no recent requests, so its health is unknown' },
  unknown: { label: 'Not judged', tone: 'muted', hint: 'the detector has not looked at it yet' },
}

export const healthReason = (health: Health, reason?: string | null) => reason || (HEALTH[health] ?? HEALTH.unknown).hint

// names joins a few names the way a person would say them.
export function names(list: string[], max = 3): string {
  if (list.length <= 1) return list[0] ?? ''
  if (list.length > max) return `${list.slice(0, max - 1).join(', ')} and ${list.length - max + 1} more`
  return `${list.slice(0, -1).join(', ')} and ${list[list.length - 1]}`
}

const are = (list: unknown[]) => (list.length === 1 ? 'is' : 'are')

// incidentTitle says what is wrong in one phrase.
export function incidentTitle(i: Pick<Incident, 'service' | 'kind' | 'status'>): string {
  if (i.status === 'recovering') return `${i.service} is recovering`
  return i.kind === 'silence' ? `${i.service} stopped reporting` : `${i.service} is degraded`
}

// headline answers the first question anyone has: is everything all right?
export function headline(services: ServiceSummary[], active: Incident[]): Headline {
  const judged = services.filter((s) => s.instrumented)
  const by = (h: ServiceSummary['health']) => judged.filter((s) => s.health === h)
  const healthy = by('healthy')
  const silent = by('no_data')
  const quiet = silent.length > 0
    ? `No requests from ${names(silent.map((s) => s.name))}${silent.length === 1 ? `, last one ${ago(silent[0].last_span_at)}` : ''}.`
    : undefined

  if (active.length === 1) return { tone: active[0].status === 'recovering' ? 'warn' : 'bad', title: incidentTitle(active[0]) }
  if (active.length > 1) {
    const services = [...new Set(active.map((i) => i.service))].sort()
    const recovering = active.every((i) => i.status === 'recovering')
    return {
      tone: recovering ? 'warn' : 'bad',
      title: `${names(services)} ${services.length === 1 ? 'needs' : 'need'} attention`,
      detail: recovering ? 'All of them are recovering.' : undefined,
    }
  }
  const degraded = by('degraded')
  if (degraded.length > 0) {
    return {
      tone: 'warn',
      title: `${names(degraded.map((s) => s.name))} ${are(degraded)} over a limit`,
      detail: 'An incident opens if the next 30 seconds are no better.',
    }
  }
  if (judged.length === 0) return { tone: 'muted', title: 'No services yet' }
  if (healthy.length === judged.length) {
    return { tone: 'good', title: judged.length === 1 ? `${judged[0].name} is healthy` : `All ${judged.length} services are healthy` }
  }
  if (healthy.length > 0) {
    const low = by('low_traffic')
    return {
      tone: 'good',
      title: `${healthy.length} of ${judged.length} services ${are(healthy)} healthy`,
      detail: quiet ?? (low.length > 0 ? `${names(low.map((s) => s.name))} ${are(low)} too quiet to judge.` : undefined),
    }
  }
  if (silent.length === judged.length) return { tone: 'warn', title: 'No requests are arriving', detail: quiet }
  return { tone: 'muted', title: 'Too few requests to judge', detail: quiet }
}
