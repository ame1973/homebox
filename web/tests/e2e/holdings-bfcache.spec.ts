import AxeBuilder from '@axe-core/playwright'
import type { Page } from '@playwright/test'
import type { components } from '../../src/lib/api/schema.d.ts'
import { holdingRestore } from '../../src/features/holdings/restore-messages.ts'
import { messages } from '../../src/lib/messages.ts'
import { test, expect } from './auth-fixture.ts'
import { leaveDocument, permitBFCache, returnFromBFCache } from './bfcache-helpers.ts'
import { noOverflow, provision, watchDomainWrites, writeContext } from './domain-helpers.ts'

const holdings = messages.holdings

test.use({ launchOptions: { channel: 'chromium', ignoreDefaultArgs: ['--disable-back-forward-cache'] }, trace: 'off', screenshot: 'off', video: 'off' })

async function createFixture(page: Page, origin: string) {
  const itemReply = await page.request.post('/api/v1/items', { headers: await writeContext(page, origin), data: { name: 'Private BFCache holding' } })
  expect(itemReply.status()).toBe(200)
  const item: components['schemas']['Item'] = await itemReply.json()
  const locationReply = await page.request.post('/api/v1/locations', { headers: await writeContext(page, origin), data: { name: 'Private BFCache room', code: 'BFCACHE-ROOM' } })
  expect(locationReply.status()).toBe(200)
  const location: components['schemas']['Location'] = await locationReply.json()
  const unitReply = await page.request.post(`/api/v1/items/${item.id}/units`, { headers: await writeContext(page, origin, item.revision), data: { location_id: location.id } })
  expect(unitReply.status()).toBe(200)
  const unit: components['schemas']['Unit'] = await unitReply.json()
  return { item, location, unit }
}

test('redacts holdings before actual BFCache and explicitly reloads current data', async ({ page, application }) => {
  await provision(page, application)
  const { item } = await createFixture(page, application.url)
  const diagnostics = await permitBFCache(page, application.url)
  const writes = watchDomainWrites(page, ['/api/v1/items', '/api/v1/units', '/api/v1/stock', '/api/v1/locations'])
  let reads = 0, sessionReads = 0
  page.on('request', (request) => {
    const path = new URL(request.url()).pathname
    if (request.method() === 'GET' && (path === `/api/v1/items/${item.id}` || path === `/api/v1/items/${item.id}/units` || path === '/api/v1/locations/tree')) reads++
    if (path === '/api/v1/auth/me') sessionReads++
  })
  await page.goto(`/items/${item.id}/holdings`)
  await expect(page.getByRole('heading', { name: JSON.stringify(item.name) })).toBeVisible()
  await expect(page.getByText(`${holdings.fields.location_id}：${JSON.stringify('Private BFCache room')}`, { exact: true })).toBeVisible()
  await page.evaluate(() => {
    window.addEventListener('pagehide', () => {
      (window as Window & { __holdingsRedacted?: boolean }).__holdingsRedacted = !document.body.innerText.includes('Private BFCache holding') && !document.body.innerText.includes('Private BFCache room')
    })
  })
  const initialReads = reads, initialSessionReads = sessionReads
  await leaveDocument(page, false)
  const current: components['schemas']['Item'] = await (await page.request.get(`/api/v1/items/${item.id}`)).json()
  const changed = await page.request.patch(`/api/v1/items/${item.id}`, { headers: await writeContext(page, application.url, current.revision), data: { name: 'Current BFCache holding' } })
  expect(changed.status()).toBe(200)
  await returnFromBFCache(page, diagnostics)
  expect(await page.evaluate(() => (window as Window & { __holdingsRedacted?: boolean }).__holdingsRedacted)).toBe(true)
  await expect(page.getByRole('heading', { name: holdingRestore.title })).toBeFocused()
  await expect(page.getByText(holdingRestore.help)).toBeVisible()
  await expect(page.getByText(messages.scan.restoreReady)).toBeVisible()
  await expect(page.locator('body')).not.toContainText('Private BFCache room')
  expect(sessionReads).toBeGreaterThan(initialSessionReads)
  expect(reads).toBe(initialReads)
  await page.getByRole('button', { name: messages.scan.restoreContinue }).click()
  await expect(page.getByRole('heading', { name: JSON.stringify('Current BFCache holding') })).toBeVisible()
  expect(reads).toBeGreaterThan(initialReads)
  expect(writes).toEqual([])
})

async function openMoveReview(page: Page, origin: string, unitID: string) {
  const response = await page.request.post('/api/v1/locations', { headers: await writeContext(page, origin), data: { name: 'Private BFCache destination', code: 'BFCACHE-DEST' } })
  expect(response.status()).toBe(200)
  const target: components['schemas']['Location'] = await response.json()
  await page.goto(`/units/${unitID}/move`)
  await page.getByRole('combobox', { name: holdings.fields.target_location_id, exact: true }).selectOption(target.id)
  await page.getByRole('button', { name: holdings.review, exact: true }).click()
  await expect(page.getByRole('alertdialog')).toContainText('BFCACHE-DEST')
  return target
}

test('preserves an unsent review when leaving is canceled', async ({ page, application }) => {
  await provision(page, application)
  const { unit } = await createFixture(page, application.url)
  await permitBFCache(page, application.url)
  const writes = watchDomainWrites(page, ['/api/v1/units'])
  await openMoveReview(page, application.url, unit.id)
  let canceled = false
  page.once('dialog', async (dialog) => { canceled = dialog.type() === 'beforeunload'; await dialog.dismiss() })
  await expect(page.goto('/api/v1/health/live', { timeout: 5_000 })).rejects.toThrow()
  expect(canceled).toBe(true)
  await expect(page).toHaveURL(new RegExp(`/units/${unit.id}/move$`))
  await expect(page.getByRole('alertdialog')).toContainText('BFCACHE-DEST')
  expect(writes).toEqual([])
})

test('does not restore an unsent review when the session expires while cached', async ({ page, application }) => {
  await provision(page, application)
  const { unit } = await createFixture(page, application.url)
  const diagnostics = await permitBFCache(page, application.url)
  const writes = watchDomainWrites(page, ['/api/v1/units'])
  await openMoveReview(page, application.url, unit.id)
  await page.evaluate(() => {
    window.addEventListener('pagehide', () => {
      (window as Window & { __reviewRedacted?: boolean }).__reviewRedacted = !document.body.innerText.includes('BFCACHE-DEST') && !document.querySelector('[role="alertdialog"]')
    })
  })
  await leaveDocument(page, true)
  expect((await page.request.post('/api/v1/auth/logout', { headers: await writeContext(page, application.url) })).status()).toBe(200)
  await returnFromBFCache(page, diagnostics)
  expect(await page.evaluate(() => (window as Window & { __reviewRedacted?: boolean }).__reviewRedacted)).toBe(true)
  await expect(page.getByRole('heading', { name: holdingRestore.title })).toBeVisible()
  await expect(page.getByText(messages.auth.expired)).toBeVisible()
  await expect(page.getByRole('alertdialog')).toHaveCount(0)
  await expect(page.locator('body')).not.toContainText('BFCACHE-DEST')
  await expect(page.getByRole('button', { name: messages.scan.restoreContinue })).toHaveCount(0)
  await page.getByRole('link', { name: messages.scan.signIn }).click()
  await expect(page).toHaveURL(/\/login$/)
  const state = JSON.stringify(await page.evaluate(() => history.state))
  expect(state).toContain(`/units/${unit.id}/move`)
  expect(state).not.toContain('BFCACHE-DEST')
  expect(writes).toEqual([])
})

test('does not replay a committed Unit move with a held response across BFCache', async ({ page, application }) => {
  await provision(page, application)
  const { unit } = await createFixture(page, application.url)
  const diagnostics = await permitBFCache(page, application.url)
  const writes = watchDomainWrites(page, ['/api/v1/units'])
  let release!: () => void, committed!: () => void, delivered!: () => void
  const held = new Promise<void>((resolve) => { release = resolve })
  const received = new Promise<void>((resolve) => { committed = resolve })
  const finished = new Promise<void>((resolve) => { delivered = resolve })
  await page.route((url) => url.pathname === `/api/v1/units/${unit.id}/move`, async (route) => {
    if (route.request().method() !== 'POST') { await route.fallback(); return }
    const response = await route.fetch()
    expect(response.status()).toBe(200)
    committed()
    await held
    try { await route.fulfill({ response }) } catch { /* The browser may abort the suspended request. */ }
    finally { delivered() }
  })
  try {
    const target = await openMoveReview(page, application.url, unit.id)
    await page.getByRole('alertdialog').getByRole('button', { name: holdings.confirmMove, exact: true }).click()
    await received
    await leaveDocument(page, true)
    await returnFromBFCache(page, diagnostics)
    await expect(page.getByRole('heading', { name: holdingRestore.title })).toBeVisible()
    await expect(page.getByText(holdingRestore.help)).toBeVisible()
    await expect(page.getByRole('alertdialog')).toHaveCount(0)
    await expect(page.locator('body')).not.toContainText('BFCACHE-DEST')
    release()
    await finished
    await expect(page.getByText(messages.scan.restoreReady)).toBeVisible()
    const current = await page.request.get(`/api/v1/units/${unit.id}`)
    expect(current.status()).toBe(200)
    expect((await current.json()).location_id).toBe(target.id)
    expect(writes.map((write) => [write.method, write.path])).toEqual([['POST', `/api/v1/units/${unit.id}/move`]])
    await page.getByRole('button', { name: messages.scan.restoreContinue }).click()
    await expect(page.getByRole('heading', { name: holdings.moveUnit })).toBeVisible()
    await expect(page.getByRole('combobox', { name: holdings.fields.target_location_id, exact: true })).toHaveValue(target.id)
    await expect(page.getByRole('button', { name: holdings.review, exact: true })).toBeEnabled()
    await expect(page.getByRole('alertdialog')).toHaveCount(0)
    expect(writes).toHaveLength(1)
  } finally { release() }
})

test('restores only the safe Stock location prefill, not an unsent quantity or note', async ({ page, application }) => {
  await provision(page, application)
  const itemReply = await page.request.post('/api/v1/items', { headers: await writeContext(page, application.url), data: { name: 'Private BFCache stock', tracking_mode: 'quantity', unit_code: 'kg', base_unit: 'g', scale_factor: 1000 } })
  expect(itemReply.status()).toBe(200)
  const item: components['schemas']['Item'] = await itemReply.json()
  const locationReply = await page.request.post('/api/v1/locations', { headers: await writeContext(page, application.url), data: { name: 'Private Stock shelf', code: 'BFCACHE-STOCK' } })
  expect(locationReply.status()).toBe(200)
  const location: components['schemas']['Location'] = await locationReply.json()
  const received = await page.request.post('/api/v1/stock/receive', { headers: await writeContext(page, application.url, item.revision), data: { item_id: item.id, target_location_id: location.id, quantity_base: 1500 } })
  expect(received.status()).toBe(200)
  const diagnostics = await permitBFCache(page, application.url)
  const writes = watchDomainWrites(page, ['/api/v1/stock'])
  await page.goto(`/items/${item.id}/stock/consume?location=${location.id}`)
  const source = page.getByRole('combobox', { name: holdings.fields.source_location_id, exact: true })
  const quantity = page.getByRole('textbox', { name: new RegExp(`^${holdings.fields.quantity_base}`) })
  const note = page.getByRole('textbox', { name: holdings.fields.note, exact: true })
  await expect(source).toHaveValue(location.id)
  await quantity.fill('783')
  await note.fill('private stock note 763489')
  await page.getByRole('button', { name: holdings.review, exact: true }).click()
  await expect(page.getByRole('alertdialog')).toContainText('private stock note 763489')
  await leaveDocument(page, true)
  await returnFromBFCache(page, diagnostics)
  await expect(page.getByRole('heading', { name: holdingRestore.title })).toBeVisible()
  await expect(page.getByText(messages.scan.restoreReady)).toBeVisible()
  await expect(page.locator('body')).not.toContainText('private stock note 763489')
  await page.getByRole('button', { name: messages.scan.restoreContinue }).click()
  await expect(source).toHaveValue(location.id)
  await expect(quantity).toHaveValue('')
  await expect(note).toHaveValue('')
  await expect(page.getByRole('alertdialog')).toHaveCount(0)
  expect(JSON.stringify(await page.evaluate(() => history.state))).not.toContain('private stock note 763489')
  expect(writes).toEqual([])
})

test('keeps the holding restoration gate accessible at 320px and 200% text', async ({ page, application }) => {
  await provision(page, application)
  const { item } = await createFixture(page, application.url)
  const diagnostics = await permitBFCache(page, application.url)
  await page.setViewportSize({ width: 320, height: 568 })
  await page.goto(`/items/${item.id}/holdings`)
  await expect(page.getByRole('heading', { name: JSON.stringify(item.name) })).toBeVisible()
  await page.locator('html').evaluate((element) => { element.style.fontSize = '200%' })
  await leaveDocument(page, false)
  await returnFromBFCache(page, diagnostics)
  await expect(page.getByText(messages.scan.restoreReady)).toBeVisible()
  await expect(page.getByRole('heading', { name: holdingRestore.title })).toBeFocused()
  for (const colorScheme of ['light', 'dark'] as const) {
    await page.emulateMedia({ colorScheme }); await expect(page.locator('html')).toHaveAttribute('data-theme', colorScheme)
    await noOverflow(page)
    expect((await new AxeBuilder({ page }).withTags(['wcag2a', 'wcag2aa', 'wcag21aa', 'wcag22aa']).analyze()).violations).toEqual([])
  }
})
