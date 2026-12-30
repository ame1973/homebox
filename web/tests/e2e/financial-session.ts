import type { Page } from '@playwright/test'
import { messages } from '../../src/lib/messages.ts'
import { expect } from './auth-fixture.ts'

// Use the real account action in a second tab, without navigating or refreshing
// the page containing the draft. Neither draft nor filters belong in login state.
export async function checkFinancialLogout(page: Page, destination: '/assets' | '/purchases', privateText: string) {
  await expect(page.locator('body')).toContainText(privateText)
  const other = await page.context().newPage()
  try {
    await other.goto('/settings/account')
    await other.getByRole('button', { name: messages.auth.logout, exact: true }).click()
    await other.getByRole('alertdialog').getByRole('button', { name: messages.auth.logout, exact: true }).click()
    await expect(other.getByText(messages.auth.logoutDone)).toBeVisible()
  } finally { await other.close() }
  await expect(page.locator('body')).not.toContainText(privateText)
  await expect(page.locator('form, textarea, input, [role="alertdialog"]')).toHaveCount(0)
  await expect(page.getByText(messages.owned.sessionClearedHelp)).toBeVisible()
  await expect(page.getByText(messages.owned.sessionClearedUncertain)).toBeVisible()
  await page.getByRole('link', { name: messages.scan.signIn, exact: true }).click()
  await expect(page).toHaveURL(/\/login$/)
  expect(await page.evaluate(() => history.state.usr)).toEqual({ notice: 'expired', returnTo: destination })
}
