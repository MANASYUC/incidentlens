import type { Evidence } from '../api/types'
import { href } from '../router'
import { count, time } from '../format'
import { errorName } from './trace'

// Citation is how one evidence ID is shown: a short label, a description
// for the tooltip, and where it links, if anywhere.
export type Citation = { id: string; label: string; title: string; to?: string }

// cite turns an evidence ID (metric:svc@time, span:trace:span, log:id,
// incident:n, release:svc:version) into something a reader can click. Unknown IDs are shown
// as-is, never dropped, so a bad citation stays visible.
export function cite(id: string, ev?: Pick<Evidence, 'logs' | 'exceptions'>): Citation {
  const [kind, ...rest] = id.split(':')
  const body = rest.join(':')
  switch (kind) {
    case 'span': {
      const [trace, span] = body.split(':')
      if (trace && span) {
        return { id, label: `trace ${trace.slice(0, 8)}`, title: `Span ${span} in trace ${trace}`, to: href(`traces/${trace}`, { span }) }
      }
      break
    }
    case 'metric': {
      const at = body.lastIndexOf('@')
      if (at > 0) {
        const svc = body.slice(0, at)
        const start = body.slice(at + 1)
        const ok = !Number.isNaN(Date.parse(start))
        return { id, label: `${svc} ${ok ? time(start) : start}`, title: `${svc}'s 30-second window starting ${start}` }
      }
      break
    }
    case 'log': {
      const group = ev?.logs.find((l) => l.example_id === id)
      if (group) {
        return {
          id, label: 'log', title: `${group.level}: ${group.message} (${group.count}×)`,
          to: group.trace_id ? href(`traces/${group.trace_id}`) : undefined,
        }
      }
      const error = ev?.exceptions?.find((e) => e.example_id === id)
      if (error) {
        return {
          id, label: 'log', title: `${errorName(error)} (${count(error.requests, 'request')})`,
          to: error.trace_id ? href(`traces/${error.trace_id}`) : undefined,
        }
      }
      return { id, label: 'log', title: id }
    }
    case 'release': {
      const [svc, ...version] = rest
      if (version.length) {
        return { id, label: `${svc} ${version.join(':')}`, title: `Version ${version.join(':')} of ${svc}`, to: href(`services/${encodeURIComponent(svc)}`) }
      }
      break
    }
    case 'incident':
      if (/^\d+$/.test(body)) return { id, label: `incident #${body}`, title: `Incident #${body}`, to: href(`incidents/${body}`) }
  }
  return { id, label: id, title: 'Unrecognised evidence ID' }
}
