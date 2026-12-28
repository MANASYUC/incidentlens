import type { Health, IncidentStatus } from '../api/types'
import { href } from '../router'

const HEALTH: Record<Health, { label: string; cls: string; hint: string }> = {
  healthy: { label: 'Healthy', cls: 'ok', hint: 'Recent windows are within the rules' },
  degraded: { label: 'Degraded', cls: 'bad', hint: 'Recent windows broke an error-rate or latency rule' },
  low_traffic: { label: 'Low traffic', cls: 'muted', hint: 'Too few recent requests to judge' },
  no_data: { label: 'No data', cls: 'warn', hint: 'No recent inbound requests, so health is unknown' },
  unknown: { label: 'Not judged', cls: 'muted', hint: 'The detector has not evaluated this service yet' },
}

// HealthBadge shows the detector's verdict. "No data" is deliberately not
// green: silence is not evidence of health.
export function HealthBadge({ health, reason, incidentId }: { health: Health; reason?: string | null; incidentId?: number | null }) {
  const h = HEALTH[health] ?? HEALTH.unknown
  const pill = (
    <span className={`pill ${h.cls}`} title={reason ?? h.hint}>
      {h.label}
    </span>
  )
  return incidentId ? <a href={href(`incidents/${incidentId}`)}>{pill}</a> : pill
}

export function StatusPill({ status }: { status: IncidentStatus }) {
  const cls = status === 'open' ? 'bad' : status === 'recovering' ? 'warn' : 'ok'
  return <span className={`pill ${cls}`}>{status}</span>
}
