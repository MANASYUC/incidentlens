import { describe, expect, it } from 'vitest'
import type { Span } from '../api/types'
import { layers } from './graph'
import { order } from './trace'
import { duration, metricRange } from './incidents'

describe('layers', () => {
  it('places callees to the right of callers', () => {
    const d = layers(['checkout', 'payment', 'inventory', 'demo-db'], [
      { from: 'checkout', to: 'payment' },
      { from: 'checkout', to: 'inventory' },
      { from: 'payment', to: 'demo-db' },
      { from: 'inventory', to: 'demo-db' },
    ])
    expect(d.get('checkout')).toBe(0)
    expect(d.get('payment')).toBe(1)
    expect(d.get('demo-db')).toBe(2)
  })

  it('terminates on a cycle', () => {
    const d = layers(['a', 'b'], [{ from: 'a', to: 'b' }, { from: 'b', to: 'a' }])
    expect(d.size).toBe(2)
  })
})

const span = (id: string, parent: string | null, start: string): Span => ({
  id, trace_id: 't', span_id: id, parent_span_id: parent, service: 's', operation: id, kind: 'server',
  start_time: start, end_time: start, duration_ms: 1, status: 'ok', http_status: null, peer_service: null,
})

describe('order', () => {
  it('nests children under parents in start order', () => {
    const rows = order([
      span('c2', 'root', '2026-01-01T00:00:03Z'),
      span('root', null, '2026-01-01T00:00:00Z'),
      span('c1', 'root', '2026-01-01T00:00:01Z'),
      span('g1', 'c1', '2026-01-01T00:00:02Z'),
    ])
    expect(rows.map((r) => `${r.span.span_id}:${r.depth}`)).toEqual(['root:0', 'c1:1', 'g1:2', 'c2:1'])
  })

  it('keeps spans whose parent is missing as roots', () => {
    const rows = order([span('orphan', 'gone', '2026-01-01T00:00:00Z')])
    expect(rows).toHaveLength(1)
    expect(rows[0].depth).toBe(0)
  })
})

describe('incident helpers', () => {
  const now = Date.parse('2026-12-22T12:10:00Z')
  it('formats duration until resolved or now', () => {
    expect(duration({ opened_at: '2026-12-22T12:00:00Z', resolved_at: '2026-12-22T12:02:05Z' }, now)).toBe('2m 5s')
    expect(duration({ opened_at: '2026-12-22T12:00:00Z', resolved_at: null }, now)).toBe('10m 0s')
  })
  it('pads the metric range and stops at now', () => {
    const r = metricRange({ first_window: '2026-12-22T12:00:00Z', last_window: '2026-12-22T12:03:00Z', resolved_at: null }, now)
    expect(r).toEqual({ from: '2026-12-22T11:55:00Z', to: '2026-12-22T12:10:00Z' })
  })
})
