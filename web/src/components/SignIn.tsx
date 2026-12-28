import { useState, type FormEvent } from 'react'
import { apiSend } from '../api/client'
import { useSession, type Session } from '../api/session'
import { Logo } from './Marks'

// SignInForm swaps a token for a session cookie. The token is not stored.
export function SignInForm({ label, onDone }: { label: string; onDone?: () => void }) {
  const { setSession } = useSession()
  const [token, setToken] = useState('')
  const [error, setError] = useState<string>()
  const [busy, setBusy] = useState(false)

  async function submit(e: FormEvent) {
    e.preventDefault()
    setBusy(true)
    setError(undefined)
    try {
      const s = await apiSend<Session>('POST', '/v1/session', { token: token.trim() })
      onDone?.()
      setSession(s)
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
      setBusy(false)
    }
  }
  return (
    <form className="signin" onSubmit={submit}>
      <label htmlFor="token">{label}</label>
      <div>
        <input id="token" type="password" autoComplete="current-password" required value={token} onChange={(e) => setToken(e.target.value)} />
        <button className="primary" disabled={busy}>
          {busy ? 'Signing in…' : 'Sign in'}
        </button>
      </div>
      {error && (
        <p className="bad" role="alert">
          Could not sign in: {error}
        </p>
      )}
    </form>
  )
}

export function SignInPage() {
  return (
    <main className="signin-page">
      <div className="panel">
        <h1><Logo size={28} /> IncidentLens</h1>
        <p>Finds which of your services broke, and shows the evidence.</p>
        <SignInForm label="Access token" />
        <p className="note">
          Both tokens are in the server's <code>deploy/.env</code> file. <code>DASHBOARD_TOKEN</code> lets you look. <code>ADMIN_TOKEN</code> also lets
          you run investigations, close incidents and use the demo.
        </p>
      </div>
    </main>
  )
}

// AdminPrompt replaces an action's result when the action needs the admin token.
export function AdminPrompt({ action, onDone }: { action: string; onDone: () => void }) {
  return (
    <div className="panel warn">
      <SignInForm label={`Enter the admin token to ${action}`} onDone={onDone} />
    </div>
  )
}
