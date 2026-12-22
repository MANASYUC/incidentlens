import { defineConfig } from '@playwright/test'

// End-to-end tests run against the full Compose stack (`docker compose up`),
// through the dashboard at E2E_BASE_URL. They are slow on purpose: incident
// detection needs real 30-second windows.
export default defineConfig({
  testDir: './e2e',
  testMatch: '**/*.e2e.ts',
  timeout: 10 * 60_000,
  expect: { timeout: 15_000 },
  retries: 0,
  workers: 1,
  reporter: process.env.CI ? [['list'], ['html', { open: 'never' }]] : 'list',
  use: {
    baseURL: process.env.E2E_BASE_URL ?? 'http://localhost:5173',
    trace: 'retain-on-failure',
    screenshot: 'only-on-failure',
  },
})
