import type { Page } from '@playwright/test'

// Collects what a browser console would show in red: script errors, failed
// requests, and React's warnings, which only a development build prints.
// Call it before the first page is opened.
export function collectErrors(page: Page): string[] {
  const errors: string[] = []
  page.on('pageerror', (e) => errors.push(e.message))
  page.on('console', (m) => m.type() === 'error' && errors.push(m.text()))
  return errors
}
