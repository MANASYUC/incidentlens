import { expect, test } from '@playwright/test'

// Filters must keep every character however fast it is typed, update the
// URL, and say "no matches" (with a way out) when they exclude everything.
// Needs the demo traffic running, so payment has traces and logs.

for (const page of ['traces', 'logs'] as const) {
  test(`${page}: fast typing in the service filter keeps every character`, async ({ page: p }) => {
    await p.goto(`/#/${page}`)
    const input = p.getByLabel('Service')
    await input.pressSequentially('payment', { delay: 0 })
    await expect(p).toHaveURL(/service=payment/, { timeout: 5000 })
    await expect(input).toHaveValue('payment')
    await expect(p.getByRole('table')).toBeVisible()

    await input.fill('')
    await input.fill('checkout') // one instant change, like a paste
    await expect(p).toHaveURL(/service=checkout/)
    await expect(input).toHaveValue('checkout')
  })
}

test('a filter that excludes everything offers to clear it', async ({ page }) => {
  await page.goto('/#/logs')
  await page.getByLabel('Search messages').fill('no-such-message-anywhere')
  await page.getByRole('button', { name: 'Search' }).click()
  await expect(page.getByText('No matches for these filters')).toBeVisible()
  await page.getByRole('button', { name: 'Clear filters' }).click()
  await expect(page.getByLabel('Search messages')).toHaveValue('')
  await expect(page.getByRole('table')).toBeVisible()
})
