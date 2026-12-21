import { useEffect, useState } from 'react'
import { fetchReady, type HealthResponse } from './api/health'

type State =
  | { kind: 'loading' }
  | { kind: 'ok'; health: HealthResponse }
  | { kind: 'error'; message: string }

export default function App() {
  const [state, setState] = useState<State>({ kind: 'loading' })

  useEffect(() => {
    const controller = new AbortController()
    fetchReady(controller.signal)
      .then((health) => setState({ kind: 'ok', health }))
      .catch((err: unknown) => {
        if (controller.signal.aborted) return
        setState({ kind: 'error', message: err instanceof Error ? err.message : String(err) })
      })
    return () => controller.abort()
  }, [])

  return (
    <main>
      <h1>IncidentLens</h1>
      <p>Observability and AI-assisted incident investigation.</p>
      <section aria-live="polite">
        <h2>API status</h2>
        {state.kind === 'loading' && <p>Checking…</p>}
        {state.kind === 'error' && <p className="bad">Cannot reach the API: {state.message}</p>}
        {state.kind === 'ok' && (
          <dl>
            <dt>Status</dt>
            <dd className={state.health.status === 'ok' ? 'good' : 'bad'}>{state.health.status}</dd>
            <dt>Database</dt>
            <dd>{state.health.database ?? 'unknown'}</dd>
            <dt>Version</dt>
            <dd>{state.health.version}</dd>
          </dl>
        )}
      </section>
    </main>
  )
}
