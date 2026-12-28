import type { Tone } from '../lib/status'

// Mark is a state's icon. Its shape says the same as its colour.
export function Mark({ tone, size = 18 }: { tone: Tone; size?: number }) {
  return (
    <svg className={`mark ${tone}`} width={size} height={size} viewBox="0 0 20 20" aria-hidden="true">
      {tone === 'good' && (
        <>
          <circle cx="10" cy="10" r="9" />
          <path d="M5.8 10.4l2.9 2.9 5.6-6.2" />
        </>
      )}
      {tone === 'bad' && (
        <>
          <path className="shape" d="M6.3 1h7.4L19 6.3v7.4L13.7 19H6.3L1 13.7V6.3z" />
          <path d="M10 5.4v5.4M10 14.2v.2" />
        </>
      )}
      {tone === 'warn' && (
        <>
          <path className="shape" d="M10 1.6 19.2 18H.8z" />
          <path d="M10 7.4v4.8M10 15v.2" />
        </>
      )}
      {tone === 'muted' && (
        <>
          <circle cx="10" cy="10" r="9" />
          <path d="M6 10h8" />
        </>
      )}
    </svg>
  )
}

// Logo is the product's own signal: a row of judged windows, one of them bad.
export function Logo({ size = 22 }: { size?: number }) {
  return (
    <svg className="logo" width={size} height={size} viewBox="0 0 24 24" aria-hidden="true">
      <path d="M2 15h3v7H2zM7 15h3v7H7zM17 15h3v7h-3z" fill="currentColor" />
      <path d="M12 3h3v19h-3z" fill="#ff6b5e" />
    </svg>
  )
}
