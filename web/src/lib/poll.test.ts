import { afterEach, beforeEach, expect, test, vi } from 'vitest'
import { poll } from './poll'

beforeEach(() => void vi.useFakeTimers())
afterEach(() => void vi.useRealTimers())

const slow = (ms: number, signal: AbortSignal) =>
  new Promise<string>((ok, fail) => {
    const id = setTimeout(() => ok('data'), ms)
    signal.addEventListener('abort', () => {
      clearTimeout(id)
      fail(new DOMException('aborted', 'AbortError'))
    })
  })

function start(ms: number) {
  const calls = { fetch: 0, data: 0, errors: [] as string[] }
  const stop = poll({
    fetch: (signal) => { calls.fetch++; return slow(ms, signal) },
    intervalMs: 5000,
    onData: () => calls.data++,
    onError: (e) => calls.errors.push(e.message),
  })
  return { calls, stop }
}

test('a response slower than the interval still arrives, without piling up requests', async () => {
  const { calls, stop } = start(6000)
  await vi.advanceTimersByTimeAsync(5500)
  expect(calls).toEqual({ fetch: 1, data: 0, errors: [] })
  await vi.advanceTimersByTimeAsync(1000)
  expect(calls).toEqual({ fetch: 1, data: 1, errors: [] })
  await vi.advanceTimersByTimeAsync(3500)
  expect(calls.fetch).toBe(2)
  stop()
})

test('a request that hangs is reported and tried again', async () => {
  const { calls, stop } = start(1e9)
  await vi.advanceTimersByTimeAsync(30_000)
  expect(calls.errors).toEqual(['No answer within 30 seconds'])
  await vi.advanceTimersByTimeAsync(5000)
  expect(calls.fetch).toBe(2)
  stop()
})

test('stopping is silent', async () => {
  const { calls, stop } = start(1000)
  stop()
  await vi.advanceTimersByTimeAsync(60_000)
  expect(calls).toEqual({ fetch: 1, data: 0, errors: [] })
})
