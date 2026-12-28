import type { BrowserContext, Page } from '@playwright/test'
import type { components } from '../../src/lib/api/schema.d.ts'
import { catalogRestore } from '../../src/features/catalog/restore-messages.ts'
import { messages } from '../../src/lib/messages.ts'
import { test, expect } from './auth-fixture.ts'
import { leaveDocument, permitBFCache, returnFromBFCache } from './bfcache-helpers.ts'
import { noOverflow, provision, watchDomainWrites, writeContext } from './domain-helpers.ts'

const text = messages.catalog
const original = 'Private catalog fixture', draft = 'Private pending edit'
type Item = components['schemas']['Item']

test.use({ launchOptions: { channel: 'chromium', ignoreDefaultArgs: ['--disable-back-forward-cache'] }, trace: 'off', screenshot: 'off', video: 'off' })

async function createItem(page: Page, origin: string) {
  const response = await page.request.post('/api/v1/items', { headers: await writeContext(page, origin), data: { name: original, notes: 'Private note' } })
  expect(response.status()).toBe(200)
  return await response.json() as Item
}

async function openReview(page: Page, item: Item) {
  await page.goto(`/items/${item.id}/edit`)
  const field = page.getByLabel(new RegExp(`^${text.fields.name}`))
  await expect(field).toHaveValue(original)
  await field.fill(draft)
  await page.getByRole('button', { name: text.review, exact: true }).click()
  await expect(page.getByRole('alertdialog')).toContainText(draft)
}

async function logout(context: BrowserContext) {
  const other = await context.newPage()
  try {
    await other.goto('/settings/account')
    await other.getByRole('button', { name: messages.auth.logout, exact: true }).click()
    await other.getByRole('alertdialog').getByRole('button', { name: messages.auth.logout, exact: true }).click()
    await expect(other.getByText(messages.auth.logoutDone)).toBeVisible()
  } finally { await other.close() }
}

async function expectRedacted(page: Page) {
  await expect(page.getByRole('alertdialog')).toHaveCount(0)
  await expect(page.locator('input, textarea')).toHaveCount(0)
  for (const secret of [original, draft, 'Private note']) await expect(page.locator('body')).not.toContainText(secret)
}

for (const mode of ['detail', 'edit'] as const) {
  test(`redacts the catalog ${mode} on real cross-tab logout`, async ({ page, application, context }) => {
    await provision(page, application)
    const item = await createItem(page, application.url)
    const writes = watchDomainWrites(page, ['/api/v1/items'])
    if (mode === 'edit') await openReview(page, item)
    else {
      await page.goto(`/items/${item.id}/view`)
      await expect(page.getByText('Private note', { exact: true })).toBeVisible()
    }
    await logout(context)
    await expectRedacted(page)
    await expect(page.getByText(messages.owned.sessionClearedUncertain)).toBeVisible()
    await page.getByRole('link', { name: messages.scan.signIn }).click()
    await expect(page).toHaveURL(/\/login$/)
    const state = (await page.evaluate(() => history.state)).usr
    expect(state.returnTo).toBe(`/items/${item.id}/${mode === 'edit' ? 'edit' : 'view'}`)
    expect(JSON.stringify(state)).not.toContain(draft)
    expect(writes).toEqual([])
  })
}

test('does not forward cached catalog filters after session expiry', async ({ page, application }) => {
  await provision(page, application)
  await createItem(page, application.url)
  const diagnostics = await permitBFCache(page, application.url)
  await page.goto('/items?q=Private')
  await expect(page.getByText(original, { exact: true })).toBeVisible()
  await leaveDocument(page, false)
  expect((await page.request.post('/api/v1/auth/logout', { headers: await writeContext(page, application.url) })).status()).toBe(200)
  await returnFromBFCache(page, diagnostics)
  await expect(page.getByText(messages.auth.expired)).toBeVisible()
  await expectRedacted(page)
  await expect(page.getByRole('button', { name: messages.scan.restoreContinue })).toHaveCount(0)
  await page.getByRole('link', { name: messages.scan.signIn }).click()
  await expect(page).toHaveURL(/\/login$/)
  expect((await page.evaluate(() => history.state)).usr.returnTo).toBe('/items')
})

test('keeps a pending review if the user cancels leaving', async ({ page, application }) => {
  await provision(page, application)
  const item = await createItem(page, application.url)
  const writes = watchDomainWrites(page, ['/api/v1/items'])
  await openReview(page, item)
  let canceled = false
  page.once('dialog', async (dialog) => { canceled = dialog.type() === 'beforeunload'; await dialog.dismiss() })
  await expect(page.goto('/api/v1/health/live', { timeout: 5_000 })).rejects.toThrow()
  expect(canceled).toBe(true)
  await expect(page.getByRole('alertdialog')).toContainText(draft)
  expect(writes).toEqual([])
})

test('ignores a late committed edit response after logout without replay', async ({ page, context, application }) => {
  const password = await provision(page, application)
  const item = await createItem(page, application.url)
  const path = `/api/v1/items/${item.id}`
  const writes = watchDomainWrites(page, ['/api/v1/items'])
  let release!: () => void, committed!: () => void, delivered!: () => void
  const held = new Promise<void>((resolve) => { release = resolve })
  const received = new Promise<void>((resolve) => { committed = resolve })
  const finished = new Promise<void>((resolve) => { delivered = resolve })
  await page.route((url) => url.pathname === path, async (route) => {
    if (route.request().method() !== 'PATCH') { await route.continue(); return }
    const response = await route.fetch()
    expect(response.status()).toBe(200)
    committed()
    await held
    try { await route.fulfill({ response }) } catch { /* The abandoned request may already be aborted. */ }
    finally { delivered() }
  })
  try {
    await openReview(page, item)
    await page.getByRole('alertdialog').getByRole('button', { name: text.confirmSave, exact: true }).click()
    await received
    await logout(context)
    await expect(page.getByText(messages.owned.sessionClearedUncertain)).toBeVisible()
    release()
    await finished
    await expectRedacted(page)
    expect((await page.request.post('/api/v1/auth/login', { headers: { Origin: application.url }, data: { username: 'owner', password } })).status()).toBe(200)
    const current = await page.request.get(path)
    expect(current.status()).toBe(200)
    expect((await current.json()).name).toBe(draft)
    expect(writes.map((write) => [write.method, write.path])).toEqual([['PATCH', path]])
  } finally { release() }
})

for (const mode of ['list', 'detail', 'edit'] as const) {
  test(`clears the catalog ${mode} before BFCache and reloads only after continuation`, async ({ page, application }) => {
    await provision(page, application)
    const item = await createItem(page, application.url)
    const diagnostics = await permitBFCache(page, application.url)
    const writes = watchDomainWrites(page, ['/api/v1/items'])
    let reads = 0, sessions = 0
    page.on('request', (request) => {
      const path = new URL(request.url()).pathname
      if (path === '/api/v1/auth/me') sessions++
      if (request.method() === 'GET' && path.startsWith('/api/v1/items')) reads++
    })
    if (mode === 'edit') await openReview(page, item)
    else {
      await page.goto(mode === 'list' ? '/items?q=Private' : `/items/${item.id}`)
      await expect(page.getByText(original, { exact: true }).first()).toBeVisible()
    }
    await page.evaluate(() => {
      window.addEventListener('pagehide', () => {
        (window as Window & { __catalogHidden?: boolean }).__catalogHidden = !document.body.innerText.includes('Private') && !document.querySelector('input, textarea, [role="alertdialog"]')
      })
    })
    const before = { reads, sessions }
    await leaveDocument(page, mode === 'edit')
    const renamed = await page.request.patch(`/api/v1/items/${item.id}`, { headers: await writeContext(page, application.url, item.revision), data: { name: 'Private new value' } })
    expect(renamed.status()).toBe(200)
    await returnFromBFCache(page, diagnostics)
    expect(await page.evaluate(() => (window as Window & { __catalogHidden?: boolean }).__catalogHidden)).toBe(true)
    await expect(page.getByRole('heading', { name: catalogRestore.title })).toBeFocused()
    await expect(page.getByText(catalogRestore.help)).toBeVisible()
    await expect(page.getByText(messages.scan.restoreReady)).toBeVisible()
    await expectRedacted(page)
    expect(sessions).toBeGreaterThan(before.sessions)
    expect(reads).toBe(before.reads)
    await noOverflow(page)
    await page.getByRole('button', { name: messages.scan.restoreContinue }).click()
    if (mode === 'edit') await expect(page.getByLabel(new RegExp(`^${text.fields.name}`))).toHaveValue('Private new value')
    else await expect(page.getByText('Private new value', { exact: true }).first()).toBeVisible()
    expect(reads).toBeGreaterThan(before.reads)
    await expect(page.getByRole('alertdialog')).toHaveCount(0)
    expect(writes).toEqual([])
  })
}
