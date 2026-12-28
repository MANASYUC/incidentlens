import AxeBuilder from '@axe-core/playwright'
import { expect, type Page } from '@playwright/test'

// Checks what a machine can check of WCAG 2.1 AA on the page as it stands:
// contrast, names for controls, headings, tables. It cannot tell whether the
// words make sense.
export async function expectAccessible(page: Page) {
  const { violations } = await new AxeBuilder({ page })
    .withTags(['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa', 'best-practice'])
    .analyze()
  const found = violations.map((v) => `${v.id}: ${v.help}\n  ${v.nodes.map((n) => n.target.join(' ')).join('\n  ')}`)
  expect(found, `accessibility problems on ${page.url()}`).toEqual([])
}
