import { useState } from 'react'
import { apiGet } from './api/client'
import type { HealthResponse } from './api/health'
import { usePoll } from './api/usePoll'
import { Demo } from './pages/Demo'
import { IncidentDetail } from './pages/IncidentDetail'
import { Incidents } from './pages/Incidents'
import { Logs } from './pages/Logs'
import { Overview } from './pages/Overview'
import { ServiceMap } from './pages/ServiceMap'
import { TraceDetail } from './pages/TraceDetail'
import { Traces } from './pages/Traces'
import { href, useRoute } from './router'

const NAV = [
  { path: '', label: 'Overview' },
  { path: 'incidents', label: 'Incidents' },
  { path: 'map', label: 'Service map' },
  { path: 'traces', label: 'Traces' },
  { path: 'logs', label: 'Logs' },
  { path: 'demo', label: 'Demo controls' },
]

export default function App() {
  const route = useRoute()
  const [minutes, setMinutes] = useState(15)
  const ready = usePoll((signal) => apiGet<HealthResponse>('/readyz', undefined, signal), [], 10000)
  const [section, id] = route.path
  const page = { minutes, setMinutes, query: route.query }

  let body
  switch (section ?? '') {
    case 'map':
      body = <ServiceMap {...page} />
      break
    case 'traces':
      body = id ? <TraceDetail traceId={id} /> : <Traces {...page} />
      break
    case 'incidents':
      body = id ? <IncidentDetail id={id} /> : <Incidents />
      break
    case 'demo':
      body = <Demo />
      break
    case 'logs':
      body = <Logs {...page} />
      break
    default:
      body = <Overview {...page} />
  }

  const apiOk = ready.data?.status === 'ok' && !ready.error
  return (
    <div className="layout">
      <nav className="sidebar">
        <div className="brand">IncidentLens</div>
        {NAV.map((n) => (
          <a key={n.label} href={href(n.path)} className={(section ?? '') === n.path ? 'active' : ''}>
            {n.label}
          </a>
        ))}
        <div className={`api-status ${apiOk ? 'good' : 'bad'}`} title={ready.error?.message}>
          ● API {apiOk ? 'connected' : ready.loading ? 'connecting' : 'unreachable'}
        </div>
      </nav>
      <main className="content">{body}</main>
    </div>
  )
}
