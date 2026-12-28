import { expect, test, type APIRequestContext, type Page } from '@playwright/test'
import { expectAccessible } from './accessible'
import { collectErrors } from './errors'

// One vertical slice through the whole product, driven like a user would:
// break the payment service, then prove the telemetry was stored, can be
// filtered, correlates traces with logs, is navigable from the service map,
// and that an incident opens and later resolves.
//
// The fault is the payment_outage scenario: payment returns 503 for 80% of
// requests. At 5 checkouts/s that is ~120 failures per 30 s window, so every
// assertion below holds with overwhelming probability, not by luck.

type Json = Record<string, unknown>

async function get<T = Json>(request: APIRequestContext, path: string): Promise<T> {
  const res = await request.get(`/api${path}`)
  expect(res.ok(), `GET ${path} -> ${res.status()}`).toBeTruthy()
  return (await res.json()) as T
}

async function post(request: APIRequestContext, path: string, body?: Json) {
  // In local dev and CI the Vite proxy adds the demo admin token.
  const res = await request.post(`/api${path}`, { data: body })
  expect(res.ok(), `POST ${path} -> ${res.status()} ${await res.text()}`).toBeTruthy()
  return res.json()
}

type Service = { name: string; health: string }
type TraceSummary = { trace_id: string; has_error: boolean; services: string[] }
type Incident = { incident_id: number; service: string; status: string }

const minute = 60_000

test('a payment outage is stored, explorable, and opens then resolves an incident', async ({ page, request }) => {
  const errors = collectErrors(page)
  await test.step('baseline: demo traffic is flowing and payment is judged healthy', async () => {
    await post(request, '/v1/demo/reset')
    await expect
      .poll(async () => {
        const { services } = await get<{ services: Service[] }>(request, '/v1/services?minutes=5')
        return services.find((s) => s.name === 'payment')?.health
      }, { timeout: 4 * minute, intervals: [5000] })
      .toBe('healthy')
  })

  const started = Date.now()
  await test.step('inject the fault through the demo controls API', async () => {
    const run = await post(request, '/v1/demo/scenarios', { scenario: 'payment_outage', duration_seconds: 150 })
    expect(run.active).toBe(true)
  })

  await test.step('failed requests are stored and the error filter returns only failures', async () => {
    await expect
      .poll(async () => {
        const { traces } = await get<{ traces: TraceSummary[] }>(request, '/v1/traces?minutes=5&service=payment&status=error')
        return traces.length
      }, { timeout: minute, intervals: [2000] })
      .toBeGreaterThan(0)
    const { traces } = await get<{ traces: TraceSummary[] }>(request, '/v1/traces?minutes=5&service=checkout&status=error')
    expect(traces.length).toBeGreaterThan(0)
    expect(traces.every((t) => t.has_error)).toBe(true)

    await page.goto('/#/traces?service=checkout&status=error&minutes=5')
    await expect(page.getByLabel('Status')).toHaveValue('error')
    const first = page.locator('table a.mono').first()
    await expect(first).toBeVisible()
    await first.click()
  })

  await test.step('the trace links checkout and payment spans to their error logs', async () => {
    await expect(page.getByRole('heading', { name: /Waterfall/ })).toBeVisible()
    const waterfall = page.locator('.waterfall')
    await expect(waterfall.getByText('checkout').first()).toBeVisible()
    await expect(waterfall.getByText('payment').first()).toBeVisible()
    await expect(page.getByRole('heading', { name: /Logs in this trace/ })).toBeVisible()
    await expect(page.locator('.pill.level-error').first()).toBeVisible()
    await expectAccessible(page)
  })

  await test.step('the red checkout → payment edge on the map opens a failing trace', async () => {
    await page.goto('/#/map?minutes=5')
    const edge = page.locator('a:has(path.edge.bad)').first()
    await expect(edge).toBeVisible()
    await edge.click()
    await expect(page).toHaveURL(/#\/traces\/[0-9a-f]{32}/)
    const id = page.url().split('#/traces/')[1].split('?')[0]
    const trace = await get<{ spans: { status: string }[] }>(request, `/v1/traces/${id}`)
    expect(trace.spans.some((s) => s.status === 'error')).toBe(true)
  })

  let incidentId = 0
  await test.step('an incident opens for payment within ~2 windows', async () => {
    await expect
      .poll(async () => {
        const { incidents } = await get<{ incidents: Incident[] }>(request, '/v1/incidents?status=active')
        incidentId = incidents.find((i) => i.service === 'payment')?.incident_id ?? 0
        return incidentId
      }, { timeout: 3 * minute, intervals: [5000] })
      .toBeGreaterThan(0)
    test.info().annotations.push({ type: 'detection', description: `${Math.round((Date.now() - started) / 1000)} s after the fault` })

    await page.goto('/#/')
    await expect(page.locator('.headline h1')).toContainText('payment')
    await expect(page.getByRole('region', { name: 'Active incidents' })).toContainText('payment degraded')
    await expect(page.getByRole('region', { name: 'Active incidents' })).toContainText(/start inside payment itself/, { timeout: 45_000 })
    await page.goto(`/#/incidents/${incidentId}`)
    await expect(page.getByRole('heading', { name: /payment degraded/ })).toBeVisible()
    await expect(page.locator('td .pill', { hasText: 'opened' })).toBeVisible()
    await expect(page.getByText(/shared traces/).first()).toBeVisible() // related checkout incident

    // The evidence-only report places the errors inside payment, cites
    // records that exist, and its trace links open the cited span.
    const inv = page.getByRole('region', { name: 'Investigation' })
    await expect(inv.locator('.report-summary')).toContainText(/payment's errors most likely start inside payment itself/)
    // The error that payment's own code recorded, with its stack trace.
    await expect(inv.getByRole('heading', { name: 'What the code reported' })).toBeVisible()
    await expect(inv.getByText('ProviderError').first()).toBeVisible()
    await expectAccessible(page)
    const rep = await get<{ problems: unknown[]; report: { hypotheses: { evidence_ids: string[] }[] } }>(
      request, `/v1/incidents/${incidentId}/report`)
    expect(rep.problems).toEqual([])
    expect(rep.report.hypotheses[0].evidence_ids.length).toBeGreaterThan(0)
    await inv.locator('a.cite', { hasText: /^trace / }).first().click()
    await expect(page).toHaveURL(/#\/traces\/[0-9a-f]{32}\?span=/)
    await expect(page.locator('.wf-row.selected')).toBeVisible()
    await page.goto(`/#/incidents/${incidentId}`)

    // The AI path end to end: queue, worker, validation and display. CI
    // runs it with the keyless stub investigator (AI_MODEL=stub).
    const ai = page.getByRole('region', { name: 'Investigation' })
    await ai.getByRole('tab', { name: 'AI (Claude)' }).click()
    await ai.getByRole('button', { name: 'Run AI investigation' }).click()
    await expect(ai.locator('.report-summary')).toContainText(/payment/, { timeout: 30_000 })
    await expect(ai.locator('.note')).toContainText(/stub|tokens in/)
    await expect(ai.getByText('Citation problems')).toHaveCount(0)
    await ai.getByRole('tab', { name: 'Evidence only' }).click()
  })

  await test.step('after reset the incident recovers and resolves', async () => {
    await post(request, '/v1/demo/reset')
    await expect
      .poll(async () => (await get<Incident>(request, `/v1/incidents/${incidentId}`)).status, {
        timeout: 4 * minute,
        intervals: [5000],
      })
      .toBe('resolved')
    await reload(page)
    await expect(page.locator('h1 .pill', { hasText: 'resolved' })).toBeVisible()
    await expect(page.getByRole('row').filter({ hasText: '3 consecutive healthy windows' })).toBeVisible()
  })

  expect(errors, 'errors in the browser console').toEqual([])
})

async function reload(page: Page) {
  await page.reload()
  await expect(page.getByRole('heading', { name: /Timeline/ })).toBeVisible()
}
