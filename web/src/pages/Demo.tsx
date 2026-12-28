import { useState } from 'react'
import { ApiError, apiGet, apiSend } from '../api/client'
import type { Scenario, ScenarioRun } from '../api/types'
import { usePoll } from '../api/usePoll'
import { AdminPrompt } from '../components/SignIn'
import { Loadable, PageHeader } from '../components/Status'
import { ago, time } from '../format'
import { href } from '../router'

const DURATION_KEY = 'incidentlens.demoMinutes'

// Demo controls start one allowlisted failure scenario at a time against the
// bundled demo app. Every scenario ends on its own; Reset ends it now.
export function Demo() {
  const status = usePoll(
    (signal) => apiGet<{ scenarios: Scenario[]; runs: ScenarioRun[] }>('/v1/demo/status', undefined, signal),
    [],
  )
  // The chosen duration survives navigation; it is the length for the next run.
  const [minutes, setMinutesState] = useState(() => Number(sessionStorage.getItem(DURATION_KEY)) || 3)
  const setMinutes = (m: number) => {
    setMinutesState(m)
    sessionStorage.setItem(DURATION_KEY, String(m))
  }
  const [busy, setBusy] = useState('')
  const [message, setMessage] = useState<{ text: string; bad?: boolean }>()
  const [needAdmin, setNeedAdmin] = useState(false)

  async function act(label: string, call: () => Promise<unknown>, ok: string) {
    setBusy(label)
    setMessage(undefined)
    try {
      await call()
      setMessage({ text: ok })
      setNeedAdmin(false)
      status.refresh()
    } catch (e) {
      if (e instanceof ApiError && (e.status === 401 || e.status === 403)) setNeedAdmin(true)
      else setMessage({ text: e instanceof Error ? e.message : String(e), bad: true })
    } finally {
      setBusy('')
    }
  }
  const start = (s: Scenario) =>
    act(s.name, () => apiSend('POST', '/v1/demo/scenarios', { scenario: s.name, duration_seconds: minutes * 60 }),
      `${s.title} started for ${minutes} min. An incident should open within about a minute and a half.`)
  const reset = () => act('reset', () => apiSend('POST', '/v1/demo/reset', undefined), 'All failures stopped. The services recover within about two minutes.')

  if (status.error instanceof ApiError && status.error.status === 404) {
    return (
      <>
        <PageHeader title="Demo controls" />
        <div className="panel muted">Demo controls are turned off on this server: it runs without the demo application.</div>
      </>
    )
  }
  const active = status.data?.runs.find((r) => r.active)
  const titles = new Map(status.data?.scenarios.map((s) => [s.name, s.title]))
  return (
    <>
      <PageHeader title="Demo controls" sub="Break the demo shop on purpose and watch how it is noticed. Every failure ends by itself.">
        <label>
          Run for{' '}
          <select value={minutes} onChange={(e) => setMinutes(Number(e.target.value))}>
            {[1, 2, 3, 5, 10].map((m) => (
              <option key={m} value={m}>
                {m} {m === 1 ? 'minute' : 'minutes'}
              </option>
            ))}
          </select>
        </label>
        <button className="danger" onClick={reset} disabled={busy !== ''}>
          {busy === 'reset' ? 'Stopping…' : 'Stop all failures'}
        </button>
      </PageHeader>

      {needAdmin && <AdminPrompt action="control the demo" onDone={() => setNeedAdmin(false)} />}
      {message && <div className={`panel ${message.bad ? 'bad' : ''}`} role="status">{message.text}</div>}
      {active && (
        <div className="panel warn" role="status">
          <strong>{titles.get(active.scenario) ?? active.scenario}</strong> is running until {time(active.ends_at)}.{' '}
          <a href={href('')}>Watch the overview</a>
        </div>
      )}

      <Loadable state={status}>
        {(d) => (
          <>
            <section className="panel scenarios">
              {d.scenarios.map((s) => (
                <article key={s.name}>
                  <div>
                    <h2>{s.title}</h2>
                    <p>{s.description}</p>
                    <p className="muted">What should happen: {s.expected}</p>
                  </div>
                  <button className="primary" onClick={() => start(s)} disabled={busy !== ''}>
                    {busy === s.name ? 'Starting…' : active?.scenario === s.name ? 'Restart' : 'Start'}
                  </button>
                </article>
              ))}
            </section>
            <section className="panel">
              <h2>Recent runs</h2>
              {d.runs.length === 0 ? (
                <p className="muted">None yet.</p>
              ) : (
                <table className="stack">
                  <thead>
                    <tr>
                      <th>Failure</th>
                      <th>Started</th>
                      <th>Ended</th>
                    </tr>
                  </thead>
                  <tbody>
                    {d.runs.map((r) => (
                      <tr key={r.run_id}>
                        <td className="name">
                          {titles.get(r.scenario) ?? r.scenario} {r.active && <span className="pill warn">running</span>}
                        </td>
                        <td>{ago(r.started_at)}</td>
                        <td>{r.active ? `ends ${time(r.ends_at)}` : r.stopped_at ? `stopped at ${time(r.stopped_at)}` : `ran out at ${time(r.ends_at)}`}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              )}
              <p className="note">These runs are never shown to the AI investigator, so it cannot simply read the answer.</p>
            </section>
          </>
        )}
      </Loadable>
    </>
  )
}
