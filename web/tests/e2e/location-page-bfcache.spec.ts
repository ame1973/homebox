import AxeBuilder from '@axe-core/playwright'
import type { Page } from '@playwright/test'
import type { components } from '../../src/lib/api/schema.d.ts'
import { locationRestore } from '../../src/features/locations/session-messages.ts'
import { messages } from '../../src/lib/messages.ts'
import { test, expect } from './auth-fixture.ts'
import { leaveDocument, permitBFCache, returnFromBFCache } from './bfcache-helpers.ts'
import { noOverflow, provision, watchDomainWrites, writeContext } from './domain-helpers.ts'

const location = messages.locations

test.use({ launchOptions: { channel: 'chromium', ignoreDefaultArgs: ['--disable-back-forward-cache'] }, trace: 'off', screenshot: 'off', video: 'off' })

async function createLocation(page: Page, origin: string) {
  const response = await page.request.post('/api/v1/locations', { headers: await writeContext(page, origin), data: { name: 'Private cached location', code: 'CACHED-LOC' } })
  expect(response.status()).toBe(200)
  return await response.json() as components['schemas']['Location']
}

test('redacts the whole location detail and explicitly reloads current data', async ({ page, application }) => {
  await provision(page, application)
  const source = await createLocation(page, application.url)
  const diagnostics = await permitBFCache(page, application.url)
  const writes = watchDomainWrites(page, ['/api/v1/locations'])
  let reads = 0, summaryReads = 0, sessionReads = 0
  page.on('request', (request) => {
    const path = new URL(request.url()).pathname
    if (request.method() === 'GET' && (path === `/api/v1/locations/${source.id}` || path === '/api/v1/locations/tree')) reads++
    if (path === `/api/v1/locations/${source.id}/summary`) summaryReads++
    if (path === '/api/v1/auth/me') sessionReads++
  })
  await page.goto(`/locations/${source.id}`)
  await expect(page.getByRole('heading', { name: source.name, exact: true })).toBeVisible()
  await expect(page.getByText(source.code, { exact: true })).toBeVisible()
  const summary = page.getByRole('region', { name: location.summaryTitle, exact: true })
  await expect(summary.getByText(location.summaryDirectUnits)).toBeVisible()
  await page.evaluate(() => {
    window.addEventListener('pagehide', () => {
      (window as Window & { __locationRedacted?: boolean }).__locationRedacted = !document.body.innerText.includes('Private cached location') && !document.body.innerText.includes('CACHED-LOC')
    })
  })
  const initialReads = reads, initialSummaryReads = summaryReads, initialSessionReads = sessionReads
  await leaveDocument(page, false)
  const changed = await page.request.patch(`/api/v1/locations/${source.id}`, { headers: await writeContext(page, application.url, source.revision), data: { name: 'Current cached location' } })
  expect(changed.status()).toBe(200)
  await returnFromBFCache(page, diagnostics)
  expect(await page.evaluate(() => (window as Window & { __locationRedacted?: boolean }).__locationRedacted)).toBe(true)
  await expect(page.getByRole('heading', { name: locationRestore.title })).toBeFocused()
  await expect(page.getByText(locationRestore.help)).toBeVisible()
  await expect(page.getByText(messages.scan.restoreReady)).toBeVisible()
  await expect(page.locator('body')).not.toContainText(source.code)
  expect(sessionReads).toBeGreaterThan(initialSessionReads)
  expect(reads).toBe(initialReads)
  expect(summaryReads).toBe(initialSummaryReads)
  await page.getByRole('button', { name: messages.scan.restoreContinue }).click()
  await expect(page.getByRole('heading', { name: 'Current cached location', exact: true })).toBeVisible()
  await expect(summary.getByText(location.summaryRestore)).toBeVisible()
  expect(reads).toBeGreaterThan(initialReads)
  expect(summaryReads).toBe(initialSummaryReads)
  const resume = summary.getByRole('button', { name: location.summaryContinue })
  await expect(resume).toHaveAttribute('aria-disabled', 'false'); await resume.click()
  await expect(summary.getByText(location.summaryDirectUnits)).toBeVisible()
  expect(summaryReads).toBeGreaterThan(initialSummaryReads)
  expect(writes).toEqual([])
})

test('preserves the explicitly selected direct scope without automatically reading it', async ({ page, application }) => {
  await provision(page, application)
  const source = await createLocation(page, application.url)
  const diagnostics = await permitBFCache(page, application.url)
  const scopes: string[] = []
  page.on('request', (request) => {
    const url = new URL(request.url())
    if (url.pathname === `/api/v1/locations/${source.id}/contents`) scopes.push(url.searchParams.get('scope') ?? '')
  })
  await page.goto(`/locations/${source.id}`)
  const region = page.getByRole('region', { name: location.contentsTitle, exact: true })
  const direct = region.getByRole('radio', { name: location.contentsDirect })
  await expect(direct).toHaveAttribute('aria-disabled', 'false'); await direct.check()
  await expect(region.getByText(location.contentsEmpty)).toBeVisible()
  expect(scopes).toEqual(['direct'])
  await leaveDocument(page, false); await returnFromBFCache(page, diagnostics)
  await page.getByRole('button', { name: messages.scan.restoreContinue }).click()
  await expect(region.getByText(location.contentsRestore)).toBeVisible()
  expect(scopes).toEqual(['direct'])
  const resume = region.getByRole('button', { name: location.contentsContinue })
  await expect(resume).toHaveAttribute('aria-disabled', 'false'); await resume.click()
  await expect(region.getByText(location.contentsEmpty)).toBeVisible()
  expect(scopes).toEqual(['direct', 'direct'])
  await expect(region.getByRole('radio', { name: location.contentsDirect })).toBeChecked()
  await page.getByRole('link', { name: location.back, exact: true }).click()
  await page.getByRole('link', { name: /Private cached location/ }).click()
  await expect(page.getByRole('region', { name: location.contentsTitle }).getByRole('radio', { name: location.contentsSubtree })).toBeChecked()
  await expect(page.getByRole('region', { name: location.summaryTitle }).getByText(location.summaryDirectUnits)).toBeVisible()
})

test('does not reveal a cached location tree after the session expires', async ({ page, application }) => {
  await provision(page, application)
  const source = await createLocation(page, application.url)
  const diagnostics = await permitBFCache(page, application.url)
  const writes = watchDomainWrites(page, ['/api/v1/locations'])
  await page.goto('/locations')
  await expect(page.locator('body')).toContainText(source.name)
  await leaveDocument(page, false)
  expect((await page.request.post('/api/v1/auth/logout', { headers: await writeContext(page, application.url) })).status()).toBe(200)
  await returnFromBFCache(page, diagnostics)
  await expect(page.getByRole('heading', { name: locationRestore.title })).toBeVisible()
  await expect(page.getByText(messages.auth.expired)).toBeVisible()
  await expect(page.locator('body')).not.toContainText(source.name)
  await expect(page.locator('body')).not.toContainText(source.code)
  await expect(page.getByRole('button', { name: messages.scan.restoreContinue })).toHaveCount(0)
  await page.getByRole('link', { name: messages.scan.signIn }).click()
  await expect(page).toHaveURL(/\/login$/)
  const state = (await page.evaluate(() => history.state)).usr
  expect(state.returnTo).toBe('/locations')
  expect(JSON.stringify(state)).not.toContain(source.name)
  expect(writes).toEqual([])
})

test('ignores a held successful restore check after cross-tab logout', async ({ page, context, application }) => {
  await provision(page, application)
  const source = await createLocation(page, application.url)
  const diagnostics = await permitBFCache(page, application.url)
  const writes = watchDomainWrites(page, ['/api/v1/locations'])
  await page.goto(`/locations/${source.id}`)
  await expect(page.getByRole('heading', { name: source.name, exact: true })).toBeVisible()
  await leaveDocument(page, false)
  let release!: () => void, requested!: () => void, delivered!: () => void
  const held = new Promise<void>((resolve) => { release = resolve })
  const seen = new Promise<void>((resolve) => { requested = resolve })
  const finished = new Promise<void>((resolve) => { delivered = resolve })
  let first = true
  await page.route((url) => url.pathname === '/api/v1/auth/me', async (route) => {
    if (!first) { await route.fallback(); return }
    first = false
    const response = await route.fetch()
    expect(response.status()).toBe(200)
    requested()
    await held
    try { await route.fulfill({ response }) } catch { /* Logout can abort the stale local check. */ }
    finally { delivered() }
  })
  const other = await context.newPage()
  try {
    await returnFromBFCache(page, diagnostics)
    await seen
    await expect(page.getByText(messages.auth.checking)).toBeVisible()
    await expect(page.getByRole('button', { name: messages.scan.restoreContinue })).toHaveCount(0)
    await other.goto('/settings/account')
    await other.getByRole('button', { name: messages.auth.logout, exact: true }).click()
    await other.getByRole('alertdialog').getByRole('button', { name: messages.auth.logout, exact: true }).click()
    await expect(other.getByText(messages.auth.logoutDone)).toBeVisible()
    await expect(page.getByText(messages.auth.expired)).toBeVisible()
    release(); await finished
    await expect(page.getByText(messages.auth.expired)).toBeVisible()
    await expect(page.getByRole('button', { name: messages.scan.restoreContinue })).toHaveCount(0)
    await expect(page.locator('body')).not.toContainText(source.name)
    await expect(page.locator('body')).not.toContainText(source.code)
    expect(writes).toEqual([])
  } finally { release(); await other.close() }
})

async function openEditReview(page: Page, id: string, name: string) {
  await page.goto(`/locations/${id}/edit`)
  await page.getByLabel(new RegExp(`^${location.name}`)).fill(name)
  await page.getByRole('button', { name: location.review, exact: true }).click()
  await expect(page.getByRole('alertdialog')).toContainText(name)
}

test('preserves a reviewed edit when the browser leave prompt is canceled', async ({ page, application }) => {
  await provision(page, application)
  const source = await createLocation(page, application.url)
  await permitBFCache(page, application.url)
  const writes = watchDomainWrites(page, ['/api/v1/locations'])
  await openEditReview(page, source.id, 'Private retained edit')
  let canceled = false
  page.once('dialog', async (dialog) => { canceled = dialog.type() === 'beforeunload'; await dialog.dismiss() })
  await expect(page.goto('/api/v1/health/live', { timeout: 5_000 })).rejects.toThrow()
  expect(canceled).toBe(true)
  await expect(page.getByRole('alertdialog')).toContainText('Private retained edit')
  expect(writes).toEqual([])
})

test('discards an unsent location edit if the session expires while cached', async ({ page, application }) => {
  await provision(page, application)
  const source = await createLocation(page, application.url)
  const diagnostics = await permitBFCache(page, application.url)
  const writes = watchDomainWrites(page, ['/api/v1/locations'])
  await openEditReview(page, source.id, 'Private expired edit')
  await leaveDocument(page, true)
  expect((await page.request.post('/api/v1/auth/logout', { headers: await writeContext(page, application.url) })).status()).toBe(200)
  await returnFromBFCache(page, diagnostics)
  await expect(page.getByRole('heading', { name: locationRestore.title })).toBeVisible()
  await expect(page.getByText(messages.auth.expired)).toBeVisible()
  await expect(page.getByRole('alertdialog')).toHaveCount(0)
  await expect(page.locator('body')).not.toContainText('Private expired edit')
  await page.getByRole('link', { name: messages.scan.signIn }).click()
  await expect(page).toHaveURL(/\/login$/)
  const state = (await page.evaluate(() => history.state)).usr
  expect(state.returnTo).toBe(`/locations/${source.id}/edit`)
  expect(JSON.stringify(state)).not.toContain('Private expired edit')
  expect(writes).toEqual([])
})

test('does not replay a committed location edit with a held reply across BFCache', async ({ page, application }) => {
  await provision(page, application)
  const source = await createLocation(page, application.url)
  const diagnostics = await permitBFCache(page, application.url)
  const writes = watchDomainWrites(page, ['/api/v1/locations'])
  let release!: () => void, committed!: () => void, delivered!: () => void
  const held = new Promise<void>((resolve) => { release = resolve })
  const received = new Promise<void>((resolve) => { committed = resolve })
  const finished = new Promise<void>((resolve) => { delivered = resolve })
  await page.route((url) => url.pathname === `/api/v1/locations/${source.id}`, async (route) => {
    if (route.request().method() !== 'PATCH') { await route.fallback(); return }
    const response = await route.fetch()
    expect(response.status()).toBe(200)
    committed()
    await held
    try { await route.fulfill({ response }) } catch { /* The browser may abort the suspended request. */ }
    finally { delivered() }
  })
  try {
    await openEditReview(page, source.id, 'Private committed edit')
    await page.getByRole('alertdialog').getByRole('button', { name: location.confirmSave, exact: true }).click()
    await received
    await leaveDocument(page, true); await returnFromBFCache(page, diagnostics)
    await expect(page.getByRole('heading', { name: locationRestore.title })).toBeVisible()
    await expect(page.getByText(locationRestore.help)).toBeVisible()
    await expect(page.getByRole('alertdialog')).toHaveCount(0)
    await expect(page.locator('body')).not.toContainText('Private committed edit')
    release(); await finished
    await expect(page.getByText(messages.scan.restoreReady)).toBeVisible()
    const current = await page.request.get(`/api/v1/locations/${source.id}`)
    expect(current.status()).toBe(200)
    expect((await current.json()).name).toBe('Private committed edit')
    expect(writes.map((write) => [write.method, write.path])).toEqual([['PATCH', `/api/v1/locations/${source.id}`]])
    await page.getByRole('button', { name: messages.scan.restoreContinue }).click()
    await expect(page.getByLabel(new RegExp(`^${location.name}`))).toHaveValue('Private committed edit')
    await expect(page.getByRole('button', { name: location.review, exact: true })).toBeEnabled()
    await expect(page.getByRole('alertdialog')).toHaveCount(0)
    expect(writes).toHaveLength(1)
  } finally { release() }
})

test('keeps the whole-page location restoration gate accessible', async ({ page, application }) => {
  await provision(page, application)
  const source = await createLocation(page, application.url)
  const diagnostics = await permitBFCache(page, application.url)
  await page.setViewportSize({ width: 320, height: 568 })
  await page.goto(`/locations/${source.id}`)
  await expect(page.getByRole('heading', { name: source.name, exact: true })).toBeVisible()
  await page.locator('html').evaluate((element) => { element.style.fontSize = '200%' })
  await leaveDocument(page, false); await returnFromBFCache(page, diagnostics)
  await expect(page.getByText(messages.scan.restoreReady)).toBeVisible()
  await expect(page.getByRole('heading', { name: locationRestore.title })).toBeFocused()
  for (const colorScheme of ['light', 'dark'] as const) {
    await page.emulateMedia({ colorScheme }); await expect(page.locator('html')).toHaveAttribute('data-theme', colorScheme)
    await noOverflow(page)
    expect((await new AxeBuilder({ page }).withTags(['wcag2a', 'wcag2aa', 'wcag21aa', 'wcag22aa']).analyze()).violations).toEqual([])
  }
})
