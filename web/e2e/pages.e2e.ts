import { expect, test } from '@playwright/test'

// Every page opens without a script error and fits a phone: nothing may make
// the page itself scroll sideways. Needs the demo traffic running.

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
    const errors: string[] = []
    page.on('pageerror', (e) => errors.push(e.message))
    await page.setViewportSize({ width: 390, height: 844 })
    await page.goto(`/#/${path}`)
    await expect(page.locator(ready).first()).toBeVisible()
    if (path === '' || path.startsWith('services')) await expect(page.locator('.chart svg').first()).toBeVisible()
    expect(await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth)).toBeLessThanOrEqual(0)
    expect(errors).toEqual([])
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
