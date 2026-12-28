import type { Health, IncidentStatus } from '../api/types'
import { HEALTH } from '../lib/status'
import { href } from '../router'
import { Mark } from './Marks'

// HealthBadge shows the detector's verdict. "No data" is deliberately not
// green: silence is not evidence of health.
export function HealthBadge({ health, incidentId }: { health: Health; incidentId?: number | null }) {
  const h = HEALTH[health] ?? HEALTH.unknown
  const badge = (
    <span className={`state ${h.tone}`}>
      <Mark tone={h.tone} size={14} /> {h.label}
    </span>
  )
  return incidentId ? <a href={href(`incidents/${incidentId}`)}>{badge}</a> : badge
}

export function StatusPill({ status }: { status: IncidentStatus }) {
  const cls = status === 'open' ? 'bad' : status === 'recovering' ? 'warn' : 'ok'
  return <span className={`pill ${cls}`}>{status}</span>
}
