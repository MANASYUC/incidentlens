import { ALL, PRODUCTION, split } from '../lib/service'

// ServiceName shows a service that runs outside production with its
// environment beside it. Production is the normal case and goes unmarked.
export function ServiceName({ name }: { name: string }) {
  const { service, environment } = split(name)
  if (environment === PRODUCTION) return <>{service}</>
  return <>{service} <span className="pill env">{environment}</span></>
}

export function EnvironmentSelect({ value, options, onChange }: { value: string; options: string[]; onChange: (v: string) => void }) {
  if (options.length < 2 && value === ALL) return null // nothing to choose from
  return (
    <select aria-label="Environment" value={value} onChange={(e) => onChange(e.target.value)}>
      <option value={ALL}>All environments</option>
      {[...new Set([...options, ...(value === ALL ? [] : [value])])].map((o) => <option key={o}>{o}</option>)}
    </select>
  )
}
