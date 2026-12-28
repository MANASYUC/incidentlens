import type { Edge } from '../api/types'

type Link = Pick<Edge, 'from' | 'to'>

// layers assigns each node a column: its longest distance from a node that
// nobody calls. With no cycles that is a clean left-to-right layout.
export function layers(nodes: string[], edges: Link[]): Map<string, number> {
  const depth = new Map(nodes.map((n) => [n, 0]))
  for (let i = 0; i < nodes.length; i++) {
    let changed = false
    for (const e of edges) {
      const d = (depth.get(e.from) ?? 0) + 1
      if (d > (depth.get(e.to) ?? 0) && d < nodes.length) {
        depth.set(e.to, d)
        changed = true
      }
    }
    if (!changed) break
  }
  return depth
}

export const NODE = { w: 176, h: 58 }
const GAP = { x: 176, y: 30 }
const PAD = 16
const LABEL_H = 24
const LOOP = 44 // room beside the outer columns for calls that go back

type Point = { x: number; y: number }
export type Placed<E> = {
  width: number
  height: number
  nodes: Map<string, Point> // top left corners
  edges: { edge: E; path: string; label: Point }[]
}

// place lays the graph out in columns. A call that skips a column gets an
// empty slot there, so its line passes between services and never behind one.
// Labels sit in the space between columns and are moved apart, so they cover
// neither a service nor each other.
export function place<E extends Link>(nodes: string[], edges: E[]): Placed<E> {
  const raw = layers(nodes, edges)
  const used = [...new Set(raw.values())].sort((a, b) => a - b)
  const depth = new Map(nodes.map((n) => [n, used.indexOf(raw.get(n)!)]))
  const columns: string[][] = []
  const put = (id: string, d: number) => (columns[d] ??= []).push(id)
  for (const n of [...nodes].sort()) put(n, depth.get(n) ?? 0)
  const known = edges.filter((e) => depth.has(e.from) && depth.has(e.to))
  const forward = known.filter((e) => depth.get(e.from)! < depth.get(e.to)!)
  const back = known.filter((e) => !forward.includes(e)) // calls that close a loop
  const left = PAD + (back.length ? LOOP : 0)
  const slot = (e: Link, d: number) => `${e.from}\n${e.to}\n${d}`
  const routes = forward.map((edge) => {
    const [a, b] = [depth.get(edge.from)!, depth.get(edge.to)!]
    const stops = [edge.from]
    for (let d = a + 1; d < b; d++) {
      put(slot(edge, d), d)
      stops.push(slot(edge, d))
    }
    return { edge, stops: [...stops, edge.to] }
  })

  // Order each column by the average position of what it connects to on the
  // left, which removes most crossings in graphs of this size.
  const rank = new Map<string, number>()
  columns.forEach((col) => {
    const weight = (id: string) => {
      const from = routes.flatMap((r) => r.stops.flatMap((s, i) => (s === id && i > 0 ? [rank.get(r.stops[i - 1]) ?? 0] : [])))
      return from.length ? from.reduce((x, y) => x + y, 0) / from.length : 0
    }
    const w = new Map(col.map((id) => [id, weight(id)]))
    col.sort((p, q) => w.get(p)! - w.get(q)! || p.localeCompare(q))
    col.forEach((id, i) => rank.set(id, i - (col.length - 1) / 2))
  })

  const rowsMax = Math.max(1, ...columns.map((c) => c.length))
  const height = PAD * 2 + rowsMax * (NODE.h + GAP.y) - GAP.y
  const pos = new Map<string, Point>()
  columns.forEach((col, d) => {
    const top = (height - (col.length * (NODE.h + GAP.y) - GAP.y)) / 2
    col.forEach((id, i) => pos.set(id, { x: left + d * (NODE.w + GAP.x), y: top + i * (NODE.h + GAP.y) }))
  })

  // Calls leave and enter a service at separate points on its side.
  const ports = new Map<string, number>()
  const isNode = new Set(nodes)
  const spread = (side: 'out' | 'in') => {
    const at = new Map<string, { key: string; other: number }[]>()
    routes.forEach((r, i) => {
      const [self, other] = side === 'out' ? [r.stops[0], r.stops[1]] : [r.stops[r.stops.length - 1], r.stops[r.stops.length - 2]]
      at.set(self, [...(at.get(self) ?? []), { key: `${side}${i}`, other: pos.get(other)!.y }])
    })
    for (const [id, list] of at) {
      list.sort((p, q) => p.other - q.other)
      list.forEach((p, i) => ports.set(p.key, pos.get(id)!.y + (NODE.h * (i + 1)) / (list.length + 1)))
    }
  }
  spread('out')
  spread('in')

  const out: Placed<E>['edges'] = routes.map(({ edge, stops }, i) => {
    let [x, y] = [pos.get(stops[0])!.x + NODE.w, ports.get(`out${i}`)!]
    let path = `M${x},${y}`
    let label: Point | undefined
    stops.slice(1).forEach((s) => {
      const p = pos.get(s)!
      const ny = isNode.has(s) ? ports.get(`in${i}`)! : p.y + NODE.h / 2
      const mid = (x + p.x) / 2
      path += ` C${mid},${y} ${mid},${ny} ${p.x},${ny}`
      label ??= { x: mid, y: (y + ny) / 2 }
      ;[x, y] = [p.x, ny]
      if (!isNode.has(s)) {
        x += NODE.w
        path += ` L${x},${ny}` // straight through its empty slot
      }
    })
    return { edge, path, label: label! }
  })

  // Move labels in the same gap apart, keeping their order.
  const gaps = new Map<number, Point[]>()
  for (const { label } of out) gaps.set(label.x, [...(gaps.get(label.x) ?? []), label])
  let bottom = height
  for (const labels of gaps.values()) {
    labels.sort((p, q) => p.y - q.y)
    labels.forEach((l, i) => {
      l.y = Math.max(l.y, i ? labels[i - 1].y + LABEL_H : LABEL_H / 2)
      bottom = Math.max(bottom, l.y + LABEL_H / 2 + 2)
    })
  }

  // A call that goes back to an earlier column runs below the whole graph.
  for (const edge of back) {
    const [a, b] = [pos.get(edge.from)!, pos.get(edge.to)!]
    const [x1, y1, x2, y2] = [a.x + NODE.w, a.y + NODE.h - 8, b.x, b.y + NODE.h - 8]
    const y = bottom + LABEL_H / 2
    const bend = LOOP * 1.3
    out.push({
      edge,
      path: `M${x1},${y1} C${x1 + bend},${y1} ${x1 + bend},${y} ${x1},${y} L${x2},${y} C${x2 - bend},${y} ${x2 - bend},${y2} ${x2},${y2}`,
      label: { x: (x1 + x2) / 2, y },
    })
    bottom = y + LABEL_H / 2 + 2
  }
  return {
    width: left * 2 + columns.length * (NODE.w + GAP.x) - GAP.x,
    height: bottom,
    nodes: new Map(nodes.map((n) => [n, pos.get(n)!])),
    edges: out,
  }
}
