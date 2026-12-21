import type { Edge } from '../api/types'

// layers assigns each node a column: its longest distance from a node that
// nobody calls. With no cycles that is a clean left-to-right layout.
export function layers(nodes: string[], edges: Pick<Edge, 'from' | 'to'>[]): Map<string, number> {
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

