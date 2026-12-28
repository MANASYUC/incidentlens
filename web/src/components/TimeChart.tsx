import { CartesianGrid, Line, LineChart, ReferenceArea, ReferenceLine, ResponsiveContainer, Tooltip, XAxis, YAxis } from 'recharts'
import { span } from '../format'
import { scale, ticks, WINDOW_MS, type Row } from '../lib/strip'

export type Series = { key: string; color: string }
export type Marker = { at: number; label: string }

type Props = {
  title: string
  data: Row[]
  series: Series[]
  from: number
  to: number
  format: (v: number) => string
  limit?: number // drawn as a labelled line when the data comes near it
  shade?: { from: number; to: number } // the unhealthy stretch
  markers?: Marker[] // moments worth a line, such as a new version
  sync?: string // charts with the same name share a crosshair
}

const clock = (t: number) => new Date(t).toLocaleTimeString([], { hour: 'numeric', minute: '2-digit' })
const tick = { fill: 'var(--muted)', fontSize: 12 }

// TimeChart draws one measure over time, one point per 30-second window.
export default function TimeChart({ title, data, series, from, to, format, limit, shade, markers = [], sync }: Props) {
  const top = Math.max(0, ...data.flatMap((r) => series.map((s) => r[s.key] ?? 0)))
  const near = limit !== undefined && (top === 0 || top > limit / 3)
  const y = scale(Math.max(top, near ? limit * 1.2 : 0))
  // A single window between two gaps has no line, so it gets a dot.
  const alone = (key: string, i: number) => data[i]?.[key] != null && data[i - 1]?.[key] == null && data[i + 1]?.[key] == null
  return (
    <figure className="chart">
      <figcaption>{title}</figcaption>
      <ResponsiveContainer width="100%" height={176}>
        <LineChart data={data} margin={{ top: 8, right: 8, bottom: 0, left: 0 }} syncId={sync} accessibilityLayer>
          <CartesianGrid vertical={false} stroke="var(--grid)" />
          <XAxis dataKey="t" type="number" domain={[data[0]?.t ?? from, to]} ticks={ticks(from, to)} tickFormatter={clock}
            tick={tick} tickLine={false} axisLine={{ stroke: 'var(--axis)' }} interval="preserveStartEnd" />
          <YAxis width={56} domain={[0, y[y.length - 1]]} ticks={y} tickFormatter={format} tick={tick} tickLine={false} axisLine={false} />
          {shade && <ReferenceArea x1={Math.max(shade.from, data[0]?.t ?? from)} x2={Math.min(shade.to, to)} fill="var(--bad-mark)" fillOpacity={0.12} strokeOpacity={0} />}
          {markers.map((m) => (
            <ReferenceLine key={m.at} x={m.at} stroke="var(--ink-soft)"
              label={{ value: m.label, position: m.at > (from + to) / 2 ? 'insideTopRight' : 'insideTopLeft', fill: 'var(--ink-soft)', fontSize: 12 }} />
          ))}
          {near && (
            <ReferenceLine y={limit} stroke="var(--ink-soft)" strokeDasharray="5 4"
              label={{ value: `limit ${format(limit)}`, position: 'insideTopLeft', fill: 'var(--ink-soft)', fontSize: 12, dy: -18 }} />
          )}
          <Tooltip isAnimationActive={false} cursor={{ stroke: 'var(--axis)' }} content={({ active, payload, label }) =>
            active && payload?.length ? (
              <div className="tip static">
                <strong>{span(Number(label), Number(label) + WINDOW_MS)}</strong>
                {payload.map((p) => (
                  <span key={String(p.dataKey)}>
                    {series.length > 1 && <i className="line-key" style={{ background: p.color }} />}
                    <b>{typeof p.value === 'number' ? format(p.value) : '—'}</b> {series.length > 1 && String(p.dataKey)}
                  </span>
                ))}
              </div>
            ) : null} />
          {series.map((s) => (
            <Line key={s.key} dataKey={s.key} stroke={s.color} strokeWidth={2} isAnimationActive={false} connectNulls={false}
              dot={({ cx, cy, index }) => alone(s.key, index) ? <circle key={index} cx={cx} cy={cy} r={2.5} fill={s.color} /> : <g key={index} />}
              activeDot={{ r: 4, stroke: 'var(--panel)', strokeWidth: 2 }} />
          ))}
        </LineChart>
      </ResponsiveContainer>
    </figure>
  )
}
