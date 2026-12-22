// Shared Recharts styling so tooltips and legends follow the light/dark
// theme instead of Recharts' fixed white tooltip.
export const tooltipProps = {
  contentStyle: {
    background: 'var(--panel)',
    border: '1px solid var(--border)',
    borderRadius: 8,
    color: 'var(--text)',
    boxShadow: '0 4px 14px rgb(0 0 0 / 0.18)',
    fontSize: 12,
  },
  labelStyle: { color: 'var(--text)', fontWeight: 600, marginBottom: 4 },
  itemStyle: { padding: 0 },
  cursor: { stroke: 'var(--muted)', strokeDasharray: '3 3' },
}

export const legendProps = { wrapperStyle: { fontSize: 12, color: 'var(--ink-soft)' } }
export const axisProps = { fontSize: 11, stroke: 'var(--muted)', tick: { fill: 'var(--muted)' } }
