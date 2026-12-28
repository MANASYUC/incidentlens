import type { Version } from '../api/types'

// The same service in another environment is stored under a name such as
// "checkout@staging". Production keeps the plain name.
export const PRODUCTION = 'production'
export const ALL = 'all' // every environment

export function split(name: string): { service: string; environment: string } {
  const [service, environment] = name.split('@')
  return { service, environment: environment || PRODUCTION }
}

// environments lists the ones these services run in, production first.
export function environments(names: string[]): string[] {
  const all = [...new Set(names.map((n) => split(n).environment))]
  return all.sort((a, b) => Number(b === PRODUCTION) - Number(a === PRODUCTION) || a.localeCompare(b))
}

export const inEnvironment = (name: string, environment: string) => environment === ALL || split(name).environment === environment

// releases are the moments a version took over from another. The oldest known
// version replaced nothing we know of. The list comes newest first.
export function releases(versions: Version[]): { version: string; at: number }[] {
  return versions.slice(0, -1).map((v) => ({ version: v.version, at: Date.parse(v.since) }))
}
