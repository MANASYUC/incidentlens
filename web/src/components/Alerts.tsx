import { useState } from 'react'
import { ApiError, apiGet, apiSend } from '../api/client'
import { useSession } from '../api/session'
import type { AlertsResponse } from '../api/types'
import { usePoll } from '../api/usePoll'
import { placeName, status, undelivered } from '../lib/alerts'
import { names } from '../lib/status'
import { href } from '../router'
import { Mark } from './Marks'
import { AdminPrompt } from './SignIn'

const useAlerts = (query: Record<string, string | number>, every: number) =>
  usePoll((signal) => apiGet<AlertsResponse>('/v1/alerts', query, signal), [JSON.stringify(query)], every)

// AlertSettings says where incidents are announced and lets an admin try it.
// The addresses are secrets in the server's settings, so they are not edited
// or shown here.
export function AlertSettings() {
  const { session } = useSession()
  const alerts = useAlerts({ limit: 50 }, 5000)
  const [step, setStep] = useState<'idle' | 'busy' | 'admin'>('idle')
  const [error, setError] = useState<string>()
  if (!alerts.data) return null
  const { targets } = alerts.data
  const last = alerts.data.alerts[0]

  const test = async () => {
    setStep('busy')
    setError(undefined)
    try {
      await apiSend('POST', '/v1/alerts/test')
      alerts.refresh()
      setStep('idle')
    } catch (e) {
      if (e instanceof ApiError && (e.status === 401 || e.status === 403)) return setStep('admin')
      setError(e instanceof Error ? e.message : String(e))
      setStep('idle')
    }
  }

  return (
    <section className="panel prose" aria-label="Alerts">
      <h2>Alerts</h2>
      {targets.length === 0 ? (
        <p>
          Nobody is told when an incident opens. To change that, put a Slack or Discord webhook address, or any other web address, in the server's
          settings as <code>ALERT_WEBHOOK_URL</code> and start it again.
        </p>
      ) : (
        <>
          <p>{names(targets.map(placeName), 5)} {targets.length === 1 ? 'is' : 'are'} told when an incident opens and when it ends.</p>
          {last && <AlertStatus alert={last} />}
          {step === 'admin' ? (
            <AdminPrompt action="send a test" onDone={() => setStep('idle')} />
          ) : (
            session?.role !== 'viewer' && <button onClick={test} disabled={step === 'busy'}>Send a test</button>
          )}
          {error && <p className="bad" role="alert">{error}</p>}
        </>
      )}
    </section>
  )
}

function AlertStatus({ alert }: { alert: AlertsResponse['alerts'][number] }) {
  const s = status(alert)
  return <p className="alert-status"><Mark tone={s.tone} size={14} /> {s.text}</p>
}

// IncidentAlerts lists what was sent about one incident.
export function IncidentAlerts({ id, active }: { id: number; active: boolean }) {
  const alerts = useAlerts({ incident_id: id }, active ? 10000 : 0)
  if (!alerts.data?.alerts.length) return null
  return <div className="alerts-sent">{[...alerts.data.alerts].reverse().map((a) => <AlertStatus key={a.alert_id} alert={a} />)}</div>
}

// AlertTrouble warns on the first page when alerts do not arrive: whoever
// relies on them would otherwise take the silence for good news.
export function AlertTrouble() {
  const alerts = useAlerts({ limit: 50 }, 30000)
  const failed = undelivered(alerts.data?.alerts ?? [])
  if (failed.length === 0) return null
  return (
    <div className="panel warn" role="status">
      {failed.map((a) => (
        <p key={a.alert_id}>
          Alerts do not reach {placeName(a.target)}: {a.error}. <a href={href('incidents')}>Send a test after fixing it</a>
        </p>
      ))}
    </div>
  )
}
