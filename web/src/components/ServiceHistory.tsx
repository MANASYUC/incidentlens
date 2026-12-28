import { Suspense } from 'react'
import type { MetricWindow, Version } from '../api/types'
import { ms, num, pct } from '../format'
import { releases } from '../lib/service'
import { rows, strip } from '../lib/strip'
import { TimeChart } from './charts'
import { Strip, StripKey } from './Strip'

// ServiceHistory shows one service over time: the detector's verdicts on top
// and, on the same time axis below, the numbers they were made from.
export function ServiceHistory({ service, windows, from, to, limits, shade, versions = [] }: {
  service: string
  windows: MetricWindow[]
  from: number
  to: number
  limits: { errorRate: number; p95: number }
  shade?: { from: number; to: number }
  versions?: Version[]
}) {
  const series = [{ key: service, color: 'var(--accent)' }]
  const markers = releases(versions).filter((r) => r.at > from && r.at < to).map((r) => ({ at: r.at, label: r.version }))
  const common = { series, from, to, shade, markers, sync: service }
  return (
    <div className="history">
      <div className="history-strip">
        <Strip large name={service} cells={strip(windows, from, to, 90)} />
      </div>
      <StripKey />
      <Suspense fallback={<div className="charts-loading" />}>
        <div className="charts">
          <TimeChart {...common} title="Failed requests" data={rows(windows, from, to, (w) => w.error_rate)} format={pct} limit={limits.errorRate} />
          <TimeChart {...common} title="Response time, 95th percentile" data={rows(windows, from, to, (w) => w.p95_ms)} format={ms} limit={limits.p95} />
          <TimeChart {...common} title="Requests per second" data={rows(windows, from, to, (w) => w.rps)} format={num} />
        </div>
      </Suspense>
    </div>
  )
}
