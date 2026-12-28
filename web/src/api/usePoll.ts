import { useCallback, useEffect, useRef, useState } from 'react'
import { poll } from '../lib/poll'

export type PollState<T> = {
  data: T | undefined
  error: Error | undefined
  loading: boolean
  // When the last successful response arrived. Shown so stale data is never
  // mistaken for live data.
  updatedAt: Date | undefined
  stale: boolean
  refresh: () => void
}

type Snapshot<T> = { key: string; data?: T; error?: Error; updatedAt?: Date; settled: boolean }

// usePoll fetches immediately and then every intervalMs (0 = once). On
// failure it keeps the last good data but marks it stale, so the UI can say
// so honestly. Results are tagged with the deps they were fetched for, so
// changing a filter never shows the previous filter's data.
export function usePoll<T>(
  fetcher: (signal: AbortSignal) => Promise<T>,
  deps: unknown[],
  intervalMs = 5000,
): PollState<T> {
  const key = JSON.stringify(deps)
  const [snap, setSnap] = useState<Snapshot<T>>({ key, settled: false })
  const [tick, setTick] = useState(0)
  const fetcherRef = useRef(fetcher)
  useEffect(() => {
    fetcherRef.current = fetcher
  })

  useEffect(() => {
    return poll({
      fetch: (signal) => fetcherRef.current(signal),
      intervalMs,
      onData: (data) => setSnap({ key, data, updatedAt: new Date(), settled: true }),
      onError: (error) => setSnap((prev) => (prev.key === key ? { ...prev, error, settled: true } : { key, error, settled: true })),
    })
  }, [key, intervalMs, tick])

  const refresh = useCallback(() => setTick((t) => t + 1), [])
  const current = snap.key === key ? snap : { key, settled: false }
  return {
    data: current.data,
    error: current.error,
    loading: !current.settled,
    updatedAt: current.updatedAt,
    stale: current.error !== undefined && current.data !== undefined,
    refresh,
  }
}
