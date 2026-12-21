import AxeBuilder from '@axe-core/playwright'
import type { BrowserContext, Page } from '@playwright/test'
import type { components } from '../../src/lib/api/schema.d.ts'
import { locationSessionClear } from '../../src/features/locations/session-messages.ts'
import { messages } from '../../src/lib/messages.ts'
import { test, expect } from './auth-fixture.ts'
import { noOverflow, provision, watchDomainWrites, writeContext } from './domain-helpers.ts'

const location = messages.locations

test.use({ trace: 'off', screenshot: 'off', video: 'off' })

async function createLocation(page: Page, origin: string) {
  const response = await page.request.post('/api/v1/locations', { headers: await writeContext(page, origin), data: { name: 'Private session location', code: 'PRIVATE-SESSION' } })
  expect(response.status()).toBe(200)
  return await response.json() as components['schemas']['Location']
}

async function signOutOtherTab(context: BrowserContext) {
  const other = await context.newPage()
  try {
    await other.goto('/settings/account')
    await other.getByRole('button', { name: messages.auth.logout, exact: true }).click()
    await other.getByRole('alertdialog').getByRole('button', { name: messages.auth.logout, exact: true }).click()
    await expect(other).toHaveURL(/\/login$/)
    await expect(other.getByText(messages.auth.logoutDone)).toBeVisible()
  } finally { await other.close() }
}

for (const transport of ['storage', 'broadcast'] as const) {
  for (const mode of ['list', 'detail'] as const) {
    test(`clears the private location ${mode} after cross-tab logout using ${transport} only`, async ({ page, context, application }) => {
      await page.addInitScript((selected) => {
        if (selected === 'storage') Object.defineProperty(window, 'BroadcastChannel', { configurable: true, value: undefined })
        else window.addEventListener = new Proxy(window.addEventListener, { apply(target, receiver, args: unknown[]) {
          return args[0] === 'storage' ? undefined : Reflect.apply(target, receiver, args)
        } })
      }, transport)
      await provision(page, application)
      const source = await createLocation(page, application.url)
      const path = mode === 'list' ? '/locations' : `/locations/${source.id}`
      if (mode === 'list' && transport === 'storage') await page.setViewportSize({ width: 320, height: 568 })
      await page.goto(path)
      if (mode === 'list' && transport === 'storage') await page.locator('html').evaluate((element) => { element.style.fontSize = '200%' })
      await expect(page.locator('body')).toContainText('Private session location')
      await expect(page.locator('body')).toContainText('PRIVATE-SESSION')
      await signOutOtherTab(context)
      await expect(page.getByText(locationSessionClear.sessionClearedHelp)).toBeVisible()
      await expect(page.getByText(locationSessionClear.sessionClearedUncertain)).toBeVisible()
      await expect(page.locator('body')).not.toContainText('Private session location')
      await expect(page.locator('body')).not.toContainText('PRIVATE-SESSION')
      if (mode === 'list' && transport === 'storage') {
        for (const colorScheme of ['light', 'dark'] as const) {
          await page.emulateMedia({ colorScheme }); await expect(page.locator('html')).toHaveAttribute('data-theme', colorScheme)
          await noOverflow(page)
          expect((await new AxeBuilder({ page }).withTags(['wcag2a', 'wcag2aa', 'wcag21aa', 'wcag22aa']).analyze()).violations).toEqual([])
        }
      }
      expect((await page.request.get(`/api/v1/locations/${source.id}`)).status()).toBe(401)
      await page.getByRole('link', { name: messages.scan.signIn }).click()
      await expect(page).toHaveURL(/\/login$/)
      const state = (await page.evaluate(() => history.state)).usr
      expect(state.returnTo).toBe(path)
      expect(JSON.stringify(state)).not.toContain('PRIVATE-SESSION')
    })
  }
}

async function openEditReview(page: Page, id: string, name: string) {
  await page.goto(`/locations/${id}/edit`)
  await page.getByLabel(new RegExp(`^${location.name}`)).fill(name)
  await page.getByRole('button', { name: location.review, exact: true }).click()
  await expect(page.getByRole('alertdialog')).toContainText(name)
}

test('clears an unsent location edit review after cross-tab logout', async ({ page, context, application }) => {
  await provision(page, application)
  const source = await createLocation(page, application.url)
  const writes = watchDomainWrites(page, ['/api/v1/locations'])
  await openEditReview(page, source.id, 'Private unsent location edit')
  await signOutOtherTab(context)
  await expect(page.getByText(locationSessionClear.sessionClearedHelp)).toBeVisible()
  await expect(page.getByRole('alertdialog')).toHaveCount(0)
  await expect(page.locator('body')).not.toContainText('Private unsent location edit')
  expect(writes).toEqual([])
})

test('withholds a committed location edit reply after logout without replaying it', async ({ page, context, application }) => {
  const password = await provision(page, application)
  const source = await createLocation(page, application.url)
  const writes = watchDomainWrites(page, ['/api/v1/locations'])
  let release!: () => void, committed!: () => void, delivered!: () => void
  const held = new Promise<void>((resolve) => { release = resolve })
  const received = new Promise<void>((resolve) => { committed = resolve })
  const finished = new Promise<void>((resolve) => { delivered = resolve })
  await page.route((url) => url.pathname === `/api/v1/locations/${source.id}`, async (route) => {
    if (route.request().method() !== 'PATCH') { await route.continue(); return }
    const response = await route.fetch()
    expect(response.status()).toBe(200)
    committed()
    await held
    try { await route.fulfill({ response }) } catch { /* Session clearance can abort the local request. */ }
    finally { delivered() }
  })
  try {
    await openEditReview(page, source.id, 'Private committed location edit')
    await page.getByRole('alertdialog').getByRole('button', { name: location.confirmSave, exact: true }).click()
    await received
    await signOutOtherTab(context)
    await expect(page.getByText(locationSessionClear.sessionClearedUncertain)).toBeVisible()
    await expect(page.getByRole('alertdialog')).toHaveCount(0)
    await expect(page.locator('body')).not.toContainText('Private committed location edit')
    release()
    await finished
    expect(writes.map((write) => [write.method, write.path])).toEqual([['PATCH', `/api/v1/locations/${source.id}`]])
    expect((await page.request.post('/api/v1/auth/login', { headers: { Origin: application.url }, data: { username: 'owner', password } })).status()).toBe(200)
    const current = await page.request.get(`/api/v1/locations/${source.id}`)
    expect(current.status()).toBe(200)
    expect((await current.json()).name).toBe('Private committed location edit')
    expect(writes).toHaveLength(1)
  } finally { release() }
})
