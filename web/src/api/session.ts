import { createContext, useCallback, useContext, useEffect, useState } from 'react'
import { apiGet, UNAUTHORIZED } from './client'

// Mirrors httpapi.SessionResponse in internal/httpapi/auth.go.
export type Session = {
  auth_required: boolean
  role: 'none' | 'viewer' | 'admin'
  demo: boolean
}

// failed is true while the API cannot be reached, so the dashboard can still
// open and say so.
export type SessionState = { session: Session | undefined; failed: boolean; setSession: (s: Session) => void }

export const SessionContext = createContext<SessionState>({ session: undefined, failed: false, setSession: () => {} })
export const useSession = () => useContext(SessionContext)

// useSessionState loads the session and reloads it whenever a request comes
// back 401, which is how an expired session leads to the sign-in page. It
// retries while the API is unreachable.
export function useSessionState(): SessionState {
  const [session, setSession] = useState<Session>()
  const [failed, setFailed] = useState(false)
  const [attempt, setAttempt] = useState(0)
  const load = useCallback(() => {
    apiGet<Session>('/v1/session')
      .then(setSession)
      .catch(() => {
        setFailed(true)
        window.setTimeout(() => setAttempt((n) => n + 1), 3000)
      })
  }, [])
  useEffect(load, [load, attempt])
  useEffect(() => {
    window.addEventListener(UNAUTHORIZED, load)
    return () => window.removeEventListener(UNAUTHORIZED, load)
  }, [load])
  return { session, failed, setSession }
}
