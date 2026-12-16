import AxeBuilder from '@axe-core/playwright'
import type { Page } from '@playwright/test'
import type { components } from '../../src/lib/api/schema.d.ts'
import { messages } from '../../src/lib/messages.ts'
import { test, expect } from './auth-fixture.ts'
import { noOverflow, provision, watchDomainWrites, writeContext } from './domain-helpers.ts'

const scan = messages.scan, holdings = messages.holdings
const barcode = '036000291452'
type Item = components['schemas']['Item']
type Location = components['schemas']['Location']

test.use({ trace: 'off', screenshot: 'off', video: 'off' })

async function createFixture(page: Page, origin: string, quantity: boolean) {
  const itemReply = await page.request.post('/api/v1/items', { headers: await writeContext(page, origin), data: {
    name: quantity ? 'Quantity scan fixture' : 'Individual scan fixture',
    ...(quantity ? { tracking_mode: 'quantity', unit_code: 'kg', base_unit: 'g', scale_factor: 1000 } : {}),
  } })
  expect(itemReply.status()).toBe(200)
  const item: Item = await itemReply.json()
  const barcodeReply = await page.request.post(`/api/v1/items/${item.id}/barcodes`, { headers: await writeContext(page, origin, item.revision), data: { symbology: 'UPC_A', raw_value: barcode } })
  expect(barcodeReply.status()).toBe(200)
  const current: Item = await (await page.request.get(`/api/v1/items/${item.id}`)).json()
  const rootReply = await page.request.post('/api/v1/locations', { headers: await writeContext(page, origin), data: { name: 'Fixture room', code: 'SCAN-ROOM' } })
  expect(rootReply.status()).toBe(200)
  const root: Location = await rootReply.json()
  const childReply = await page.request.post('/api/v1/locations', { headers: await writeContext(page, origin, root.revision), data: { name: 'Fixture box', code: 'SCAN-BOX', parent_id: root.id } })
  expect(childReply.status()).toBe(200)
  const child: Location = await childReply.json()
  const holdingReply = quantity
    ? await page.request.post('/api/v1/stock/receive', { headers: await writeContext(page, origin, current.revision), data: { item_id: item.id, target_location_id: child.id, quantity_base: 1500 } })
    : await page.request.post(`/api/v1/items/${item.id}/units`, { headers: await writeContext(page, origin, current.revision), data: { location_id: child.id } })
  expect(holdingReply.status()).toBe(200)
  return { item, child }
}

async function search(page: Page) {
  await page.goto('/scan')
  await page.getByRole('textbox', { name: scan.input }).fill(barcode)
  await expect(page.getByRole('button', { name: scan.search })).toBeEnabled()
  await page.getByRole('button', { name: scan.search }).click()
}

for (const quantity of [false, true]) {
  test(`opens the actual ${quantity ? 'stock' : 'Unit'} location from an exact barcode result`, async ({ page, application }) => {
    await provision(page, application)
    const { item, child } = await createFixture(page, application.url, quantity)
    await page.setViewportSize({ width: 320, height: 568 })
    await search(page)
    const link = page.getByRole('link', { name: `${holdings.nav}：${JSON.stringify(item.name)} ${JSON.stringify(item.id)}` })
    await expect(link).toHaveAttribute('href', `/items/${item.id}/holdings`)
    expect(new URL(page.url()).search).toBe('')

    // Change the Item after the search: the destination must read current data.
    const current: Item = await (await page.request.get(`/api/v1/items/${item.id}`)).json()
    const renamed = await page.request.patch(`/api/v1/items/${item.id}`, { headers: await writeContext(page, application.url, current.revision), data: { name: 'Current fixture name' } })
    expect(renamed.status()).toBe(200)
    const writes = watchDomainWrites(page, ['/api/v1/items', '/api/v1/units', '/api/v1/stock', '/api/v1/locations'])
    await link.click()
    await expect(page).toHaveURL(new RegExp(`/items/${item.id}/holdings$`))
    await expect(page.getByRole('heading', { name: JSON.stringify('Current fixture name') })).toBeVisible()
    await expect(page.getByText(quantity ? JSON.stringify(child.name) : `${holdings.fields.location_id}：${JSON.stringify(child.name)}`, { exact: true })).toBeVisible()
    await expect(page.getByRole('heading', { name: quantity ? holdings.stock : holdings.units, exact: true })).toBeVisible()
    if (quantity) await expect(page.getByText('1,500 "g"', { exact: true })).toBeVisible()
    else await expect(page.getByText(holdings.statuses.stored, { exact: true })).toBeVisible()
    expect(writes).toEqual([])
    await noOverflow(page)
    expect((await new AxeBuilder({ page }).withTags(['wcag2a', 'wcag2aa', 'wcag21aa', 'wcag22aa']).analyze()).violations).toEqual([])
  })
}

test('requires a current session at the holdings destination and does not forward the barcode', async ({ page, application }) => {
  await provision(page, application)
  const { item } = await createFixture(page, application.url, false)
  await search(page)
  const link = page.getByRole('link', { name: `${holdings.nav}：${JSON.stringify(item.name)} ${JSON.stringify(item.id)}` })
  await expect(link).toBeVisible()
  expect((await page.request.post('/api/v1/auth/logout', { headers: await writeContext(page, application.url) })).status()).toBe(200)
  const writes = watchDomainWrites(page, ['/api/v1/items', '/api/v1/units', '/api/v1/stock'])
  await link.click()
  await expect(page).toHaveURL(/\/login$/)
  expect(JSON.stringify(await page.evaluate(() => history.state))).not.toContain(barcode)
  expect((await page.request.get(`/api/v1/items/${item.id}/units`)).status()).toBe(401)
  expect(writes).toEqual([])
})

test('shows a missing Item instead of inventing empty holdings after a lookup', async ({ page, application }) => {
  await provision(page, application)
  const itemReply = await page.request.post('/api/v1/items', { headers: await writeContext(page, application.url), data: { name: 'Deleted scan fixture' } })
  expect(itemReply.status()).toBe(200)
  const item: Item = await itemReply.json()
  expect((await page.request.post(`/api/v1/items/${item.id}/barcodes`, { headers: await writeContext(page, application.url, item.revision), data: { symbology: 'UPC_A', raw_value: barcode } })).status()).toBe(200)
  await search(page)
  const link = page.getByRole('link', { name: `${holdings.nav}：${JSON.stringify(item.name)} ${JSON.stringify(item.id)}` })
  await expect(link).toBeVisible()
  const current: Item = await (await page.request.get(`/api/v1/items/${item.id}`)).json()
  expect((await page.request.delete(`/api/v1/items/${item.id}`, { headers: await writeContext(page, application.url, current.revision) })).status()).toBe(200)
  const writes = watchDomainWrites(page, ['/api/v1/items', '/api/v1/units', '/api/v1/stock'])
  await link.click()
  await expect(page.getByRole('heading', { name: holdings.missing, exact: true })).toBeVisible()
  await expect(page.getByRole('heading', { name: holdings.emptyUnits, exact: true })).toHaveCount(0)
  await expect(page.getByRole('heading', { name: holdings.emptyStock, exact: true })).toHaveCount(0)
  expect(writes).toEqual([])
})

test('withholds holdings when the location read fails and retries only on request', async ({ page, application }) => {
  await provision(page, application)
  const { item, child } = await createFixture(page, application.url, false)
  await search(page)
  const link = page.getByRole('link', { name: `${holdings.nav}：${JSON.stringify(item.name)} ${JSON.stringify(item.id)}` })
  await expect(link).toBeVisible()
  let reads = 0
  await page.route((url) => url.pathname === '/api/v1/locations/tree', async (route) => {
    reads++
    if (reads === 1) {
      await route.fulfill({ status: 503, contentType: 'application/json', body: '{"error":{"code":"SERVICE_UNAVAILABLE"}}' })
      return
    }
    await route.continue()
  })
  const writes = watchDomainWrites(page, ['/api/v1/items', '/api/v1/units', '/api/v1/stock', '/api/v1/locations'])
  await link.click()
  await expect(page.getByText(messages.locations.busy)).toBeVisible()
  await expect(page.getByText(`${holdings.fields.location_id}：${JSON.stringify(child.name)}`, { exact: true })).toHaveCount(0)
  await expect(page.getByRole('heading', { name: holdings.emptyUnits, exact: true })).toHaveCount(0)
  expect(reads).toBe(1)
  await page.getByRole('button', { name: holdings.refresh }).click()
  await expect(page.getByText(`${holdings.fields.location_id}：${JSON.stringify(child.name)}`, { exact: true })).toBeVisible()
  expect(reads).toBe(2)
  expect(writes).toEqual([])
})
