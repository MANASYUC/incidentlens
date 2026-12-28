import { expect, test } from '@playwright/test'
import { expectAccessible } from './accessible'
import { collectErrors } from './errors'

// Every page opens without a script error and fits a phone: nothing may make
// the page itself scroll sideways. Every page also passes an accessibility
// check, in light and in dark. Needs the demo traffic running.

const pages = [
  ['', '.headline h1'],
  ['services/checkout', '.strip.large'],
  ['incidents', 'h1'],
  ['map', '.map'],
  ['traces', 'table'],
  ['logs', 'table'],
  ['connect', '.snippet'],
  ['demo', '.scenarios'],
] as const

for (const [path, ready] of pages) {
  test(`${path || 'overview'} fits a phone and raises no error`, async ({ page }) => {
    const errors = collectErrors(page)
    await page.setViewportSize({ width: 390, height: 844 })
    await page.goto(`/#/${path}`)
    await expect(page.locator(ready).first()).toBeVisible()
    if (path === '' || path.startsWith('services')) await expect(page.locator('.chart svg').first()).toBeVisible()
    expect(await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth)).toBeLessThanOrEqual(0)
    expect(errors).toEqual([])
    await expectAccessible(page)
  })

  test(`${path || 'overview'} is accessible in dark mode`, async ({ page }) => {
    await page.emulateMedia({ colorScheme: 'dark' })
    await page.goto(`/#/${path}`)
    await expect(page.locator(ready).first()).toBeVisible()
    await expectAccessible(page)
  })
}

test('the time range is part of the URL and follows from page to page', async ({ page }) => {
  await page.goto('/#/?minutes=60')
  await expect(page.getByLabel('Time range')).toHaveValue('60')
  await page.getByRole('link', { name: 'Traces', exact: true }).click()
  await expect(page).toHaveURL(/traces\?minutes=60/)
  await page.getByLabel('Time range').selectOption('5')
  await expect(page).toHaveURL(/minutes=5/)
})

// What someone sees right after installing, whatever the stack has recorded.
for (const path of ['', 'incidents', 'map', 'traces', 'logs']) {
  test(`${path || 'overview'} with nothing recorded is accessible`, async ({ page }) => {
    await page.route(/\/v1\/(incidents|traces|logs|services|services\/graph)(\?|$)/, async (route) => {
      const response = await route.fetch()
      const body = Object.entries((await response.json()) as Record<string, unknown>)
      await route.fulfill({ response, json: Object.fromEntries(body.map(([k, v]) => [k, Array.isArray(v) ? [] : v])) })
    })
    await page.goto(`/#/${path}`)
    await expect(page.locator('.panel.empty')).toBeVisible()
    await expectAccessible(page)
  })
}
