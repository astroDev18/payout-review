import AxeBuilder from '@axe-core/playwright'
import { expect, test, type Page } from '@playwright/test'

// The public front page, and the tutorial played through its first half as a visitor would.

async function axe(page: Page) {
  const results = await new AxeBuilder({ page }).analyze()
  const serious = results.violations.filter((v) => v.impact === 'serious' || v.impact === 'critical')
  expect(serious.map((v) => `${v.id}: ${v.help} (${v.nodes.length})`)).toEqual([])
}

test('the landing page', async ({ page }, info) => {
  await page.goto('/')
  await expect(page.getByRole('heading', { level: 1 })).toContainText('Every payout investigated')
  await expect(page.getByRole('link', { name: /Play the 5-minute tutorial/ })).toHaveAttribute('href', '/app/?tour=1')
  await page.waitForLoadState('networkidle')
  await page.screenshot({ path: `screenshots/${info.project.name}/landing.png`, animations: 'disabled' })
  await page.screenshot({ path: `screenshots/${info.project.name}/landing-full.png`, animations: 'disabled', fullPage: true })
  await axe(page)
})

test('the landing page on a phone', async ({ page }, info) => {
  test.skip(info.project.name !== 'desktop-1440', 'one phone shot is enough')
  await page.setViewportSize({ width: 390, height: 844 })
  await page.goto('/')
  await page.waitForLoadState('networkidle')
  await page.screenshot({ path: 'screenshots/landing-phone.png', animations: 'disabled', fullPage: true })
  await axe(page)
})

test('the tutorial: a case that must not pay, claimed, refused, rejected, audited', async ({ page }, info) => {
  await page.addInitScript(() => localStorage.setItem('payout-review.user', 'reviewer-1'))
  await page.goto('/app/?tour=1')
  const bar = page.getByRole('region', { name: 'Tutorial' })
  await expect(bar).toContainText('Welcome to the review desk')
  await bar.getByRole('button', { name: 'Start' }).click()
  await expect(bar).toContainText('The queue')
  await bar.getByRole('button', { name: 'Find me a case that must not pay' }).click()
  await expect(page).toHaveURL(/\/app\/cases\//)
  await expect(bar).toContainText('Claim the case')
  await page.getByRole('button', { name: /Claim case/ }).click()
  // Claiming ticks the step off by itself.
  await expect(bar).toContainText('Read why it was flagged')
  await expect(page.getByText(/Approval is blocked/)).toBeVisible()
  await page.waitForLoadState('networkidle')
  await page.screenshot({ path: `screenshots/${info.project.name}/tutorial.png`, animations: 'disabled' })
  await axe(page)
  await bar.getByRole('button', { name: /Next/ }).click()
  await expect(bar).toContainText('Try to approve it')
  await expect(page.getByRole('button', { name: /Approve/ })).toBeDisabled()
  await page.getByPlaceholder('What you checked and why').fill('Hard stop; tutorial run.')
  await page.getByRole('button', { name: /Reject/ }).click()
  await expect(bar).toContainText('Read the audit trail')
  await bar.getByRole('button', { name: 'Open the audit trail' }).click()
  await expect(page).toHaveURL(/\/audit$/)
})
