// poll calls fetch now and then every intervalMs (0 = once), and returns a
// function that stops it. A tick is skipped while a request is still running:
// cancelling it instead would mean that a response slower than the interval
// never arrives. A request that takes longer than timeoutMs fails, so a
// connection that hangs is reported and tried again.
export function poll<T>({ fetch, intervalMs, onData, onError, timeoutMs = 30_000 }: {
  fetch: (signal: AbortSignal) => Promise<T>
  intervalMs: number
  onData: (data: T) => void
  onError: (e: Error) => void
  timeoutMs?: number
}): () => void {
  let stopped = false
  let running: AbortController | undefined
  const run = async () => {
    if (running) return
    const controller = new AbortController()
    running = controller
    let timedOut = false
    const timer = setTimeout(() => {
      timedOut = true
      controller.abort()
    }, timeoutMs)
    try {
      const data = await fetch(controller.signal)
      if (!stopped) onData(data)
    } catch (e) {
      if (stopped) return
      if (timedOut) onError(new Error(`No answer within ${timeoutMs / 1000} seconds`))
      else onError(e instanceof Error ? e : new Error(String(e)))
    } finally {
      clearTimeout(timer)
      running = undefined
    }
  }
  void run()
  const id = intervalMs > 0 ? setInterval(() => void run(), intervalMs) : undefined
  return () => {
    stopped = true
    clearInterval(id)
    running?.abort()
  }
}
