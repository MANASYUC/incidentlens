import { useState } from 'react'
import { ApiError, apiGet, apiSend } from '../api/client'
import type { Scenario, ScenarioRun } from '../api/types'
import { usePoll } from '../api/usePoll'
import { Loadable, PageHeader } from '../components/Status'
import { ago, time } from '../format'
import { href } from '../router'

const TOKEN_KEY = 'incidentlens.demoToken'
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
  const [token, setToken] = useState(() => sessionStorage.getItem(TOKEN_KEY) ?? '')
  const [needToken, setNeedToken] = useState(false)

  async function act(label: string, call: () => Promise<unknown>, ok: string) {
    setBusy(label)
    setMessage(undefined)
    try {
      await call()
      setMessage({ text: ok })
      setNeedToken(false)
      status.refresh()
    } catch (e) {
      if (e instanceof ApiError && e.status === 401) setNeedToken(true)
      setMessage({ text: e instanceof Error ? e.message : String(e), bad: true })
    } finally {
      setBusy('')
    }
  }
  const start = (s: Scenario) =>
    act(s.name, () => apiSend('POST', '/v1/demo/scenarios', { scenario: s.name, duration_seconds: minutes * 60 }, token || undefined),
      `${s.title} started for ${minutes} min. An incident should open within about a minute and a half.`)
  const reset = () => act('reset', () => apiSend('POST', '/v1/demo/reset', undefined, token || undefined), 'All faults cleared.')

  if (status.error instanceof ApiError && status.error.status === 404) {
    return (
      <>
        <PageHeader title="Demo controls" />
        <div className="panel muted">Demo controls are turned off on this server (DEMO_ADMIN_TOKEN is not set).</div>
      </>
    )
  }
  const active = status.data?.runs.find((r) => r.active)
  return (
    <>
      <PageHeader title="Demo controls" state={status}>
        <label className="small">
          Next run lasts{' '}
          <select value={minutes} onChange={(e) => setMinutes(Number(e.target.value))}>
            {[1, 2, 3, 5, 10].map((m) => (
              <option key={m} value={m}>
                {m} min
              </option>
            ))}
          </select>
        </label>
        <button className="danger" onClick={reset} disabled={busy !== ''}>
          {busy === 'reset' ? 'Resetting…' : 'Reset all faults'}
        </button>
      </PageHeader>

      {needToken && (
        <div className="panel warn">
          <label>
            Demo admin token{' '}
            <input
              type="password"
              value={token}
              onChange={(e) => {
                setToken(e.target.value)
                sessionStorage.setItem(TOKEN_KEY, e.target.value)
              }}
            />
          </label>{' '}
          <span className="small">The server rejected the request. Enter DEMO_ADMIN_TOKEN and try again.</span>
        </div>
      )}
      {message && <div className={`panel ${message.bad ? 'bad' : ''}`} role="status">{message.text}</div>}
      {active && (
        <div className="panel warn">
          Running: <strong>{active.scenario}</strong> for {Math.round(active.params.duration_seconds / 60 * 10) / 10} min,
          ends at {time(active.ends_at)}.{' '}
          <a href={href('incidents', {})}>Watch incidents</a>
        </div>
      )}

      <Loadable state={status}>
        {(d) => (
          <>
            <section className="scenarios">
              {d.scenarios.map((s) => (
                <div className="panel" key={s.name}>
                  <h2>{s.title}</h2>
                  <p>{s.description}</p>
                  <p className="muted small">Expected: {s.expected}</p>
                  <button className="primary" onClick={() => start(s)} disabled={busy !== ''}>
                    {busy === s.name ? 'Starting…' : active?.scenario === s.name ? 'Restart' : 'Start'}
                  </button>
                </div>
              ))}
            </section>
            <section className="panel">
              <h2>Recent runs</h2>
              {d.runs.length === 0 ? (
                <p className="muted">No scenarios run yet.</p>
              ) : (
                <table>
                  <thead>
                    <tr>
                      <th>Run</th>
                      <th>Scenario</th>
                      <th>Started</th>
                      <th>Ended</th>
                    </tr>
                  </thead>
                  <tbody>
                    {d.runs.map((r) => (
                      <tr key={r.run_id}>
                        <td>#{r.run_id}</td>
                        <td>
                          {r.scenario} {r.active && <span className="pill warn">running</span>}
                        </td>
                        <td>{ago(r.started_at)}</td>
                        <td>{r.active ? `ends ${time(r.ends_at)}` : r.stopped_at ? `reset at ${time(r.stopped_at)}` : `ran out at ${time(r.ends_at)}`}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              )}
              <p className="muted small">
                Runs are recorded as ground truth for checking detection. The AI investigator never sees them.
              </p>
            </section>
          </>
        )}
      </Loadable>
    </>
  )
}
