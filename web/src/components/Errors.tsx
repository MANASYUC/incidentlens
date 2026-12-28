import type { ReactNode } from 'react'

type Shown = { service: string; type: string; message: string; stacktrace?: string }

// ErrorItem shows an error the way the code reported it. The stack trace is
// folded away: it is long, and the type and message usually say enough.
export function ErrorItem({ e, children }: { e: Shown; children?: ReactNode }) {
  return (
    <li className="error-item">
      <p>
        <strong>{e.type || 'Error'}</strong> {e.message}
      </p>
      <p className="muted">
        In {e.service}
        {children}
      </p>
      {e.stacktrace && <StackTrace text={e.stacktrace} />}
    </li>
  )
}

export function StackTrace({ text }: { text: string }) {
  return (
    <details className="stacktrace">
      <summary>Stack trace</summary>
      <pre tabIndex={0}>{text}</pre>
    </details>
  )
}
