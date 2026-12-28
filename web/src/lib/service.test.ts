import { describe, expect, it } from 'vitest'
import type { Evidence, ExceptionRow } from '../api/types'
import { cite } from './report'
import { ALL, environments, inEnvironment, releases, split } from './service'
import { errorsIn } from './trace'

describe('service names', () => {
  it('splits the environment off a stored name', () => {
    expect(split('checkout@staging')).toEqual({ service: 'checkout', environment: 'staging' })
    expect(split('checkout')).toEqual({ service: 'checkout', environment: 'production' })
  })
  it('lists the environments with production first', () => {
    expect(environments(['a@staging', 'a', 'b@dev', 'b@staging'])).toEqual(['production', 'dev', 'staging'])
  })
  it('keeps every service when no environment is asked for', () => {
    expect(['a', 'a@staging'].filter((n) => inEnvironment(n, ALL))).toEqual(['a', 'a@staging'])
    expect(['a', 'a@staging'].filter((n) => inEnvironment(n, 'production'))).toEqual(['a'])
    expect(['a', 'a@staging'].filter((n) => inEnvironment(n, 'staging'))).toEqual(['a@staging'])
  })
})

describe('releases', () => {
  it('skips the first version ever seen, which replaced nothing', () => {
    const v = (version: string, since: string) => ({ version, since, last_seen: since })
    expect(releases([v('1.1.0', '2026-12-28T12:00:00Z'), v('1.0.0', '2026-12-27T12:00:00Z')])).toEqual([
      { version: '1.1.0', at: Date.parse('2026-12-28T12:00:00Z') },
    ])
    expect(releases([v('1.0.0', '2026-12-27T12:00:00Z')])).toEqual([])
  })
})

const err = (over: Partial<ExceptionRow>): ExceptionRow => ({
  id: 'span:t:s1', recorded_at: '2026-12-28T12:00:00Z', service: 'payment', span_id: 's1', type: 'TimeoutError', message: 'too slow', stacktrace: '', ...over,
})

describe('errorsIn', () => {
  it('shows an error once when both its span and its log carry it, with the stack trace', () => {
    const list = errorsIn([err({}), err({ id: 'log:1', stacktrace: 'at pay()' })])
    expect(list).toHaveLength(1)
    expect(list[0].stacktrace).toBe('at pay()')
  })
  it('keeps different errors apart, and the same error in two services', () => {
    expect(errorsIn([err({}), err({ message: 'other' }), err({ service: 'checkout', span_id: 's0' })])).toHaveLength(3)
  })
  it('finds a merged error from any span that carried it', () => {
    const rows = [err({}), err({ id: 'span:t:s2', span_id: 's2' })]
    expect(errorsIn(rows, 's2')).toHaveLength(1)
    expect(errorsIn(rows, 's9')).toHaveLength(0)
  })
})

describe('cite', () => {
  const ev = {
    logs: [],
    exceptions: [{ service: 'payment', type: 'TimeoutError', message: 'too slow', requests: 3, example_id: 'log:7', trace_id: 'abc', first: '', last: '' }],
    releases: [{ id: 'release:payment@staging:1.1.0', service: 'payment@staging', version: '1.1.0', previous: '1.0.0', since: '2026-12-28T12:00:00Z' }],
  } as unknown as Evidence
  it('links a release to its service', () => {
    expect(cite('release:payment@staging:1.1.0', ev)).toMatchObject({ label: 'payment@staging 1.1.0', to: '#/services/payment%40staging' })
    expect(cite('release:payment:2:rc1').label).toBe('payment 2:rc1')
  })
  it('names the error behind a log', () => {
    expect(cite('log:7', ev)).toMatchObject({ label: 'log', title: 'TimeoutError: too slow (3 requests)', to: '#/traces/abc' })
  })
})
