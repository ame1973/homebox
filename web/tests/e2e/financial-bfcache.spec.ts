import type { Page } from '@playwright/test'
import { financialRestore } from '../../src/features/financial-corrections/restore-messages.ts'
import { messages } from '../../src/lib/messages.ts'
import { test, expect } from './auth-fixture.ts'
import { leaveDocument, permitBFCache, returnFromBFCache } from './bfcache-helpers.ts'
import { provision, watchDomainWrites, writeContext } from './domain-helpers.ts'

const { purchases, assets, scan } = messages
const field = (page: Page, name: string) => page.getByLabel(new RegExp(`^${name}`))
test.use({ launchOptions: { channel: 'chromium', ignoreDefaultArgs: ['--disable-back-forward-cache'] }, trace: 'off', screenshot: 'off', video: 'off' })

async function suspend(page: Page, review: string, marker: string, beforeLeaving?: () => Promise<void>) {
  await page.getByRole('button', { name: review, exact: true }).click()
  await expect(page.getByRole('alertdialog')).toContainText(marker)
  await page.evaluate(marker => {
    window.addEventListener('pagehide', () => {
      const probe = window as Window & { __financeCleared?: boolean }
      probe.__financeCleared = !document.body.textContent?.includes(marker) && !document.querySelector('form, textarea, input, [role="alertdialog"]')
    }, { once: true })
  }, marker)
  await beforeLeaving?.()
  await leaveDocument(page, true)
}

async function restored(page: Page, diagnostics: Awaited<ReturnType<typeof permitBFCache>>) {
  await returnFromBFCache(page, diagnostics)
  expect(await page.evaluate(() => (window as Window & { __financeCleared?: boolean }).__financeCleared)).toBe(true)
  await expect(page.getByRole('heading', { name: financialRestore.title })).toBeFocused()
  await expect(page.getByText(financialRestore.help)).toBeVisible()
  await expect(page.locator('form, textarea, input, [role="alertdialog"]')).toHaveCount(0)
}

test('drops a reviewed receipt before BFCache and waits for explicit continuation to read the updated purchase', async ({ page, application }) => {
  await provision(page, application)
  const response = await page.request.post('/api/v1/purchases', { headers: await writeContext(page, application.url),
    data: { merchant_name: '合成測試商家', currency: 'JPY', purchased_at: '2026-11-07T10:00:00Z', receipt_note: '原始備註' } })
  expect(response.status()).toBe(200)
  const purchase = await response.json(), diagnostics = await permitBFCache(page, application.url)
  const writes = watchDomainWrites(page, ['/api/v1/purchases'])
  let reads = 0, checks = 0
  page.on('request', request => {
    const path = new URL(request.url()).pathname
    if (path.startsWith('/api/v1/purchases')) reads++
    if (path === '/api/v1/auth/me') checks++
  })
  await page.goto(`/purchases/${purchase.id}/edit`)
  const note = field(page, purchases.fields.receipt_note)
  await expect(note).toHaveValue('原始備註')
  await note.fill('未確認的收據')
  await suspend(page, purchases.review, '未確認的收據')
  const before = { reads, checks }
  const changed = await page.request.patch(`/api/v1/purchases/${purchase.id}`, { headers: await writeContext(page, application.url, purchase.revision), data: { receipt_note: '最新備註' } })
  expect(changed.status()).toBe(200)
  await restored(page, diagnostics)
  await expect(page.getByText(scan.restoreReady)).toBeVisible()
  expect(checks).toBeGreaterThan(before.checks)
  expect(reads).toBe(before.reads)
  await page.getByRole('button', { name: scan.restoreContinue }).click()
  await expect(note).toHaveValue('最新備註')
  expect(reads).toBeGreaterThan(before.reads)
  expect(writes).toHaveLength(0)
})

test('never replays a purchase submitted before BFCache when the server committed but the reply was delayed', async ({ page, application }) => {
  await provision(page, application)
  const diagnostics = await permitBFCache(page, application.url)
  const writes = watchDomainWrites(page, ['/api/v1/purchases'])
  let release!: () => void, report!: (status: number) => void, delivered!: () => void
  const held = new Promise<void>(resolve => { release = resolve })
  const committed = new Promise<number>(resolve => { report = resolve })
  const finished = new Promise<void>(resolve => { delivered = resolve })
  await page.route(url => url.pathname === '/api/v1/purchases', async route => {
    if (route.request().method() !== 'POST') { await route.fallback(); return }
    const response = await route.fetch()
    report(response.status())
    await held
    try { await route.fulfill({ response }) } catch { /* Suspension can cancel the original request. */ }
    finally { delivered() }
  })
  try {
    await page.goto('/purchases/new')
    await field(page, purchases.fields.merchant_name).fill('只送一次的採購')
    await field(page, purchases.fields.purchased_at).fill('2026-11-07T10:00:00Z')
    await field(page, purchases.fields.currency).fill('JPY')
    await suspend(page, purchases.review, '只送一次的採購', async () => {
      await page.getByRole('alertdialog').getByRole('button', { name: purchases.confirmCreate }).click()
      expect(await committed).toBe(200)
    })
    await restored(page, diagnostics)
    release(); await finished
    await page.getByRole('button', { name: scan.restoreContinue }).click()
    await expect(field(page, purchases.fields.merchant_name)).toHaveValue('')
    const current = await page.request.get('/api/v1/purchases')
    expect(current.status()).toBe(200)
    expect((await current.json()).data).toEqual([expect.objectContaining({ merchant_name: '只送一次的採購' })])
    expect(writes).toHaveLength(1)
  } finally { release() }
})

test('requires login without restoring an Asset review when signed out during BFCache', async ({ page, application }) => {
  await provision(page, application)
  const item = await page.request.post('/api/v1/items', { headers: await writeContext(page, application.url), data: { name: '測試資產' } })
  expect(item.status()).toBe(200)
  const owner = await item.json()
  const unit = await page.request.post(`/api/v1/items/${owner.id}/units`, { headers: await writeContext(page, application.url, owner.revision), data: { location_id: null } })
  expect(unit.status()).toBe(200)
  const { id } = await unit.json(), diagnostics = await permitBFCache(page, application.url)
  const writes = watchDomainWrites(page, ['/api/v1/units', '/api/v1/assets'])
  await page.goto(`/assets/${id}/edit`)
  const select = (label: string) => page.getByRole('combobox', { name: new RegExp(`^${label}`) })
  await select(assets.fields.cost_basis).selectOption('manual')
  await field(page, assets.fields.currency).fill('JPY')
  await field(page, assets.fields.manual_acquisition_minor).fill('74852')
  await select(assets.fields.usage_unit).selectOption('times')
  for (const key of ['service_decision', 'retirement_decision', 'residual_decision'] as const) await select(assets.fields[key]).selectOption('unknown')
  await suspend(page, assets.review, '74852')
  expect((await page.request.post('/api/v1/auth/logout', { headers: await writeContext(page, application.url) })).status()).toBe(200)
  await restored(page, diagnostics)
  await expect(page.getByText(messages.auth.expired)).toBeVisible()
  await expect(page.getByRole('button', { name: scan.restoreContinue })).toHaveCount(0)
  await page.getByRole('link', { name: scan.signIn }).click()
  await expect(page).toHaveURL(/\/login$/)
  expect(await page.evaluate(() => history.state.usr)).toEqual({ notice: 'expired', returnTo: '/assets' })
  expect(writes).toHaveLength(0)
})
