import { useEffect, useRef, useState } from 'react'
import { apiGet, apiSend } from './api/client'
import type { HealthResponse } from './api/health'
import { SessionContext, useSessionState, type Session } from './api/session'
import type { IncidentsResponse } from './api/types'
import { usePoll } from './api/usePoll'
import { ErrorBoundary } from './components/ErrorBoundary'
import { Logo } from './components/Marks'
import { SignInPage } from './components/SignIn'
import { DEFAULT_RANGE, rangeOf } from './lib/range'
import { ALL } from './lib/service'
import { Connect } from './pages/Connect'
import { Demo } from './pages/Demo'
import { IncidentDetail } from './pages/IncidentDetail'
import { Incidents } from './pages/Incidents'
import { Logs } from './pages/Logs'
import { Overview } from './pages/Overview'
import { Service } from './pages/Service'
import { ServiceMap } from './pages/ServiceMap'
import { TraceDetail } from './pages/TraceDetail'
import { Traces } from './pages/Traces'
import { href, navigate, useRoute } from './router'

const NAV = [
  { path: '', label: 'Overview', ranged: true, scoped: true },
  { path: 'incidents', label: 'Incidents' },
  { path: 'map', label: 'Service map', ranged: true, scoped: true },
  { path: 'traces', label: 'Traces', ranged: true },
  { path: 'logs', label: 'Logs', ranged: true },
  { path: 'connect', label: 'Connect an app' },
  { path: 'demo', label: 'Demo controls' },
]

export default function App() {
  const state = useSessionState()
  const { session, failed, setSession } = state
  if (!session && !failed) return null // a moment, until the first answer
  const signedOut = session?.auth_required && session.role === 'none'
  return (
    <SessionContext value={state}>
      {signedOut ? <SignInPage /> : <Dashboard session={session} onSignOut={async () => setSession(await apiSend<Session>('DELETE', '/v1/session'))} />}
    </SessionContext>
  )
}

function Dashboard({ session, onSignOut }: { session: Session | undefined; onSignOut: () => void }) {
  const route = useRoute()
  const [section, id] = route.path
  // The time range lives in the URL, so a link shows what its sender saw, and
  // is remembered from page to page.
  const [kept, setKept] = useState(DEFAULT_RANGE)
  const asked = rangeOf(route.query.get('minutes'))
  if (asked && asked !== kept) setKept(asked)
  const minutes = asked ?? kept
  const setMinutes = (m: number) => {
    setKept(m)
    navigate(route.path.map(encodeURIComponent).join('/'), { ...Object.fromEntries(route.query.entries()), minutes: String(m) })
  }
  // So is the environment: whoever looks at production keeps looking at it.
  const [keptEnv, setKeptEnv] = useState(ALL)
  const askedEnv = route.query.get('env')
  if (askedEnv && askedEnv !== keptEnv) setKeptEnv(askedEnv)
  const env = askedEnv ?? keptEnv
  const setEnv = (e: string) => {
    setKeptEnv(e)
    navigate(route.path.map(encodeURIComponent).join('/'), { ...Object.fromEntries(route.query.entries()), env: e })
  }
  const ready = usePoll((signal) => apiGet<HealthResponse>('/readyz', undefined, signal), [], 10000)
  const active = usePoll((signal) => apiGet<IncidentsResponse>('/v1/incidents', { status: 'active', limit: 50 }, signal), [])
  const open = active.data?.incidents.length ?? 0

  useEffect(() => {
    document.title = `${open ? `(${open}) ` : ''}IncidentLens`
  }, [open])
  const page = route.path.join('/')
  const nav = useRef<HTMLDivElement>(null)
  useEffect(() => {
    window.scrollTo(0, 0)
    // On a phone the links are one scrolling row; keep the current one in it.
    const [row, link] = [nav.current, nav.current?.querySelector<HTMLElement>('[aria-current]')]
    if (row && link) row.scrollLeft = link.offsetLeft - (row.clientWidth - link.clientWidth) / 2
  }, [page])

  const props = { minutes, setMinutes, query: route.query }
  const scope = { env, setEnv }
  let body
  switch (section ?? '') {
    case 'services':
      body = id ? <Service name={id} {...props} /> : <Overview {...props} {...scope} active={active} />
      break
    case 'map':
      body = <ServiceMap {...props} {...scope} />
      break
    case 'traces':
      body = id ? <TraceDetail traceId={id} /> : <Traces {...props} />
      break
    case 'incidents':
      body = id ? <IncidentDetail id={id} /> : <Incidents query={route.query} />
      break
    case 'connect':
      body = <Connect />
      break
    case 'demo':
      body = <Demo />
      break
    case 'logs':
      body = <Logs {...props} />
      break
    default:
      body = <Overview {...props} {...scope} active={active} />
  }

  const apiOk = ready.data?.status === 'ok' && !ready.error
  const range = { minutes: kept === DEFAULT_RANGE ? undefined : String(kept) }
  const here = section === 'services' ? '' : (section ?? '')
  return (
    <div className="layout">
      <nav className="sidebar" aria-label="Main">
        <a className="brand" href={href('')}>
          <Logo /> IncidentLens
        </a>
        <div className="nav-links" ref={nav}>
          {NAV.filter((n) => n.path !== 'demo' || session?.demo !== false).map((n) => (
            <a key={n.label} href={href(n.path, { ...(n.ranged && range), ...(n.scoped && { env: keptEnv === ALL ? undefined : keptEnv }) })} aria-current={here === n.path ? 'page' : undefined}>
              {n.label}
              {n.path === 'incidents' && open > 0 && <span className="badge" aria-label={`${open} active`}>{open}</span>}
            </a>
          ))}
        </div>
        <div className="nav-foot">
          {!apiOk && !ready.loading && (
            <p role="alert">No connection to the server. Trying again.</p>
          )}
          {session && session.role !== 'none' && (
            <button className="signout" onClick={onSignOut} title={session.role === 'admin' ? 'You can also run investigations and close incidents' : 'You can look, but not change anything'}>
              Sign out ({session.role})
            </button>
          )}
        </div>
      </nav>
      <main className="content">
        <ErrorBoundary key={page}>{body}</ErrorBoundary>
      </main>
    </div>
  )
}
