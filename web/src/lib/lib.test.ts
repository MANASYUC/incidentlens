import { describe, expect, it } from 'vitest'
import type { IncidentEvent, Span } from '../api/types'
import { layers } from './graph'
import { isoMs, order, timeline } from './trace'
import { brief, duration, metricRange } from './incidents'
import { cite } from './report'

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
  start_time: start, end_time: start, duration_ms: 1, status: 'ok', status_message: null, http_status: null, peer_service: null, version: null,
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
  it('shortens a long run of the same event and hides nothing else', () => {
    const e = (kind: string, n: number) => ({ kind, message: `${kind} ${n}` }) as IncidentEvent
    const events = [e('opened', 0), ...[1, 2, 3, 4, 5, 6].map((n) => e('unhealthy', n)), e('recovering', 7), e('resolved', 8)]
    const rows = brief(events)
    expect(rows.map((r) => ('hidden' in r ? `(${r.hidden.length})` : r.event.message)))
      .toEqual(['opened 0', 'unhealthy 1', '(4)', 'unhealthy 6', 'recovering 7', 'resolved 8'])
    expect(rows.flatMap((r) => ('hidden' in r ? r.hidden : [r.event]))).toEqual(events)
  })
  it('pads the metric range and stops at the newest complete window', () => {
    const r = metricRange({ first_window: '2026-12-22T12:00:00Z', last_window: '2026-12-22T12:03:00Z', resolved_at: null }, now)
    expect(r).toEqual({ from: '2026-12-22T11:55:00Z', to: '2026-12-22T12:09:30Z' })
  })
})

describe('trace timeline', () => {
  const span = (id: string, start: string, ms: number) =>
    ({ span_id: id, start_time: start, duration_ms: ms }) as Span
  it('keeps sub-millisecond precision', () => {
    expect(isoMs('2026-12-22T12:00:00.000300Z') - isoMs('2026-12-22T12:00:00Z')).toBeCloseTo(0.3, 3)
  })
  it('measures the trace from the spans, not millisecond-rounded times', () => {
    // A 1.3 ms root with children 0.4 ms and 0.1 ms inside it.
    const spans = [
      span('root', '2026-12-22T12:00:00.000100Z', 1.3),
      span('a', '2026-12-22T12:00:00.000500Z', 0.4),
      span('b', '2026-12-22T12:00:00.001200Z', 0.1),
    ]
    const { total, place } = timeline(spans)
    expect(total).toBeCloseTo(1.3, 6)
    expect(place(spans[0])).toEqual({ left: 0, width: 100 })
    const a = place(spans[1])
    expect(a.left).toBeCloseTo(30.77, 1)
    expect(a.width).toBeCloseTo(30.77, 1)
    const b = place(spans[2])
    expect(b.left + b.width).toBeLessThanOrEqual(100)
  })
})

describe('cite', () => {
  it('links a span to its trace with the span preselected', () => {
    const c = cite('span:abcdef1234567890:99aa')
    expect(c.label).toBe('trace abcdef12')
    expect(c.to).toBe('#/traces/abcdef1234567890?span=99aa')
  })
  it('names a metric window by service and time, without a link', () => {
    const c = cite('metric:payment@2026-12-22T17:45:30Z')
    expect(c.label.startsWith('payment ')).toBe(true)
    expect(c.to).toBeUndefined()
  })
  it('links a log to its trace and shows the message', () => {
    const logs = [{ level: 'ERROR', message: 'boom', count: 3, first: '', last: '', example_id: 'log:e1', trace_id: 't1' }]
    const c = cite('log:e1', { logs })
    expect(c.title).toBe('ERROR: boom (3×)')
    expect(c.to).toBe('#/traces/t1')
  })
  it('links incidents and keeps unknown IDs visible', () => {
    expect(cite('incident:2').to).toBe('#/incidents/2')
    expect(cite('nonsense').label).toBe('nonsense')
  })
})
