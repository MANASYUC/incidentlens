import { describe, expect, it } from 'vitest'
import type { Incident, MetricWindow, ServiceSummary } from '../api/types'
import { NODE, place } from './graph'
import { headline, names } from './status'
import { describe as say, rows, strip, ticks } from './strip'

const T = Date.parse('2026-12-28T12:00:00Z')
const win = (i: number, over: Partial<MetricWindow> = {}): MetricWindow => ({
  id: `w${i}`, service: 'payment', window_start: new Date(T + i * 30_000).toISOString(), request_count: 10, error_count: 0,
  error_rate: 0, rps: 0.3, p50_ms: 5, p95_ms: 9, verdict: 'healthy', verdict_reason: 'within limits', ...over,
})

describe('strip', () => {
  it('has one cell per window, with gaps kept', () => {
    const c = strip([win(0), win(1, { verdict: 'unhealthy', error_count: 4, verdict_reason: 'too many errors' }), win(3, { verdict: 'insufficient' })], T, T + 150_000)
    expect(c.map((x) => x.state)).toEqual(['healthy', 'unhealthy', 'none', 'low', 'none'])
    expect(c[1]).toMatchObject({ requests: 10, errors: 4, reason: 'too many errors' })
    expect(say(c)).toBe('1 unhealthy, 1 healthy, 1 with too few requests to judge, 2 without requests')
  })
  it('shows the worst window when several share a cell', () => {
    const c = strip([win(0), win(1), win(2, { verdict: 'unhealthy' }), win(3)], T, T + 4 * 30_000, 2)
    expect(c.map((x) => x.state)).toEqual(['healthy', 'unhealthy'])
    expect(c[0].requests).toBe(20)
  })
  it('never exceeds the number of cells asked for', () => {
    expect(strip([], T + 7_000, T + 6 * 3600_000).length).toBeLessThanOrEqual(61)
  })
})

describe('chart rows', () => {
  it('leaves a hole where nothing was recorded', () => {
    const r = rows([win(0), win(2)], T, T + 90_000, (w) => w.p95_ms)
    expect(r.map((x) => x.payment)).toEqual([9, undefined, 9])
  })
  it('puts ticks on round clock times', () => {
    const t = ticks(T + 10_000, T + 15 * 60_000)
    expect(t.length).toBeLessThanOrEqual(6)
    expect(t.every((x) => x % 60_000 === 0)).toBe(true)
  })
})

const svc = (name: string, health: ServiceSummary['health'], over: Partial<ServiceSummary> = {}): ServiceSummary => ({
  name, health, health_reason: null, first_seen_at: '', last_span_at: null, requests: 1, errors: 0, error_rate: 0, rps: 1, p95_ms: 1,
  instrumented: true, active_incident_id: null, max_p95_ms: 500, environment: '', version: null, version_since: null, ...over,
})
const inc = (service: string, over: Partial<Incident> = {}) => ({ service, kind: 'health', status: 'open', ...over }) as Incident

describe('headline', () => {
  it('names the service with the incident', () => {
    expect(headline([svc('a', 'degraded')], [inc('a')])).toMatchObject({ tone: 'bad', title: 'a is degraded' })
    expect(headline([], [inc('a', { kind: 'silence' })]).title).toBe('a stopped reporting')
    expect(headline([], [inc('b'), inc('a')])).toMatchObject({ tone: 'bad', title: 'a and b need attention' })
  })
  it('calls all healthy only when every service is', () => {
    expect(headline([svc('a', 'healthy'), svc('b', 'healthy'), svc('db', 'unknown', { instrumented: false })], []))
      .toEqual({ tone: 'good', title: 'All 2 services are healthy' })
    const h = headline([svc('a', 'healthy'), svc('b', 'no_data')], [])
    expect(h.title).toBe('1 of 2 services is healthy')
    expect(h.detail).toContain('No requests from b')
  })
  it('never calls silence or a bad window healthy', () => {
    expect(headline([svc('a', 'no_data')], []).tone).toBe('warn')
    expect(headline([svc('a', 'degraded'), svc('b', 'healthy')], []).tone).toBe('warn')
    expect(headline([svc('a', 'low_traffic')], []).tone).toBe('muted')
  })
  it('shortens long lists', () => {
    expect(names(['a', 'b', 'c', 'd', 'e'])).toBe('a, b and 3 more')
  })
})

describe('place', () => {
  const edge = (from: string, to: string) => ({ from, to })
  // Points along the path's segments, close enough together to notice a node.
  const points = (path: string) => {
    const n = path.match(/-?[\d.]+/g)!.map(Number)
    const kinds = path.match(/[MCL]/g)!
    const out: [number, number][] = []
    let i = 0
    let [x, y] = [0, 0]
    for (const k of kinds) {
      if (k === 'C') {
        const [a, b, c, d, e, f] = n.slice(i, i + 6)
        for (let t = 0; t <= 1; t += 0.05) {
          const u = 1 - t
          out.push([u ** 3 * x + 3 * u * u * t * a + 3 * u * t * t * c + t ** 3 * e, u ** 3 * y + 3 * u * u * t * b + 3 * u * t * t * d + t ** 3 * f])
        }
        ;[x, y] = [e, f]
        i += 6
      } else {
        const [e, f] = n.slice(i, i + 2)
        if (k === 'L') for (let t = 0; t <= 1; t += 0.05) out.push([x + (e - x) * t, y + (f - y) * t])
        ;[x, y] = [e, f]
        i += 2
      }
    }
    return out
  }
  const graphs = {
    shop: [edge('checkout', 'payment'), edge('checkout', 'inventory'), edge('payment', 'db'), edge('inventory', 'db'), edge('checkout', 'db')],
    fan: ['a', 'b', 'c', 'd', 'e'].map((t) => edge('gateway', t)),
    loop: [edge('a', 'b'), edge('b', 'c'), edge('c', 'a')],
  }
  for (const [name, edges] of Object.entries(graphs)) {
    it(`${name}: no line or label covers a service, no two labels touch`, () => {
      const nodes = [...new Set(edges.flatMap((e) => [e.from, e.to]))]
      const g = place(nodes, edges)
      expect(g.edges).toHaveLength(edges.length)
      const inside = (x: number, y: number, m: number) =>
        [...g.nodes.values()].some((p) => x > p.x + m && x < p.x + NODE.w - m && y > p.y + m && y < p.y + NODE.h - m)
      for (const e of g.edges) {
        expect(points(e.path).filter(([x, y]) => inside(x, y, 1))).toEqual([])
        expect(inside(e.label.x, e.label.y, -10)).toBe(false)
        expect(e.label.y + 12).toBeLessThanOrEqual(g.height)
        for (const [x, y] of points(e.path)) {
          expect(x).toBeGreaterThanOrEqual(0)
          expect(x).toBeLessThanOrEqual(g.width)
          expect(y).toBeLessThanOrEqual(g.height)
        }
      }
      for (const a of g.edges) for (const b of g.edges) {
        if (a !== b && Math.abs(a.label.x - b.label.x) < 130) expect(Math.abs(a.label.y - b.label.y)).toBeGreaterThanOrEqual(24)
      }
    })
  }
})
