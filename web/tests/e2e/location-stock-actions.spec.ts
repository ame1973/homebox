import AxeBuilder from '@axe-core/playwright'
import type { Page } from '@playwright/test'
import type { components } from '../../src/lib/api/schema.d.ts'
import { stockContentsActions } from '../../src/features/locations/stock-contents-messages.ts'
import { messages } from '../../src/lib/messages.ts'
import { quoteExactText } from '../../src/lib/text-literal.ts'
import { test, expect } from './auth-fixture.ts'
import { noOverflow, provision, watchDomainWrites, writeContext } from './domain-helpers.ts'

const location = messages.locations, holdings = messages.holdings

test.use({ trace: 'off', screenshot: 'off', video: 'off' })

async function fixture(page: Page, origin: string, quantity = 1500) {
  const sourceReply = await page.request.post('/api/v1/locations', { headers: await writeContext(page, origin), data: { name: 'Stock source', code: 'SOURCE-STOCK' } })
  const targetReply = await page.request.post('/api/v1/locations', { headers: await writeContext(page, origin), data: { name: 'Stock target', code: 'TARGET-STOCK' } })
  expect(sourceReply.status()).toBe(200); expect(targetReply.status()).toBe(200)
  const source: components['schemas']['Location'] = await sourceReply.json()
  const target: components['schemas']['Location'] = await targetReply.json()
  const itemReply = await page.request.post('/api/v1/items', { headers: await writeContext(page, origin), data: { name: 'Recorded quantity', tracking_mode: 'quantity', unit_code: 'kg', base_unit: 'g', scale_factor: 1000 } })
  expect(itemReply.status()).toBe(200)
  const item: components['schemas']['Item'] = await itemReply.json()
  const stockReply = quantity > 0
    ? await page.request.post('/api/v1/stock/receive', { headers: await writeContext(page, origin, item.revision), data: { item_id: item.id, target_location_id: source.id, quantity_base: quantity } })
    : await page.request.post('/api/v1/stock/adjust', { headers: await writeContext(page, origin, item.revision), data: { item_id: item.id, target_location_id: source.id, quantity_base: 0, reason: 'Fixture zero count' } })
  expect(stockReply.status()).toBe(200)
  return { source, target, item }
}

function actionName(action: string, itemID: string, locationID: string) {
  return `${action}：${stockContentsActions.item} ${quoteExactText(itemID)}；${stockContentsActions.location} ${quoteExactText(locationID)}`
}

async function openContents(page: Page, locationID: string) {
  await page.goto(`/locations/${locationID}`)
  const region = page.getByRole('region', { name: location.contentsTitle, exact: true })
  const button = region.getByRole('button', { name: location.contentsOpen })
  await expect(button).toHaveAttribute('aria-disabled', 'false'); await button.click()
  await expect(region.getByText(location.contentsStock, { exact: true })).toBeVisible()
  return region
}

test('opens the actual source and transfers stock only after review', async ({ page, application }) => {
  await provision(page, application)
  const { source, target, item } = await fixture(page, application.url)
  const writes = watchDomainWrites(page, ['/api/v1/items', '/api/v1/locations', '/api/v1/stock', '/api/v1/units'])
  await page.setViewportSize({ width: 320, height: 568 })
  const region = await openContents(page, source.id)
  const link = region.getByRole('link', { name: actionName(stockContentsActions.transfer, item.id, source.id) })
  const route = `/items/${item.id}/stock/transfer?location=${source.id}`
  await expect(link).toHaveAttribute('href', route)
  await page.locator('html').evaluate((element) => { element.style.fontSize = '200%' })
  await noOverflow(page)
  expect((await new AxeBuilder({ page }).withTags(['wcag2a', 'wcag2aa', 'wcag21aa', 'wcag22aa']).analyze()).violations).toEqual([])
  await link.click()
  await expect(page).toHaveURL(new RegExp(`/items/${item.id}/stock/transfer\\?location=${source.id}$`))
  await expect(page.getByRole('combobox', { name: holdings.fields.source_location_id, exact: true })).toHaveValue(source.id)
  await page.getByRole('combobox', { name: holdings.fields.target_location_id, exact: true }).selectOption(target.id)
  await page.getByLabel(new RegExp(`^${holdings.fields.quantity_base}`)).fill('500')
  expect(writes).toEqual([])
  await page.getByRole('button', { name: holdings.review, exact: true }).click()
  const dialog = page.getByRole('alertdialog')
  await expect(dialog).toContainText('SOURCE-STOCK'); await expect(dialog).toContainText('TARGET-STOCK')
  expect(writes).toEqual([])
  await dialog.getByRole('button', { name: holdings.confirms.transfer, exact: true }).click()
  await expect(page.getByText(holdings.done, { exact: true })).toBeVisible()
  const response = await page.request.get(`/api/v1/inventory?item_id=${item.id}`)
  expect(response.status()).toBe(200)
  const rows: components['schemas']['StockList'] = await response.json()
  expect(rows.data.find((row) => row.location_id === source.id)?.quantity_base).toBe(1000)
  expect(rows.data.find((row) => row.location_id === target.id)?.quantity_base).toBe(500)
  expect(writes.map((write) => [write.method, write.path])).toEqual([['POST', '/api/v1/stock/transfer']])
  await page.reload()
  await expect(page.getByText('1,000 "g"', { exact: true })).toBeVisible()
  await expect(page.getByText('500 "g"', { exact: true })).toBeVisible()
})

test('uses a descendant Stock row rather than the parent location as the consume source', async ({ page, application }) => {
  await provision(page, application)
  const { source: root, item } = await fixture(page, application.url)
  const currentRoot: components['schemas']['Location'] = await (await page.request.get(`/api/v1/locations/${root.id}`)).json()
  const childReply = await page.request.post('/api/v1/locations', { headers: await writeContext(page, application.url, currentRoot.revision), data: { name: 'Stock child', code: 'CHILD-STOCK', parent_id: root.id } })
  expect(childReply.status()).toBe(200)
  const child: components['schemas']['Location'] = await childReply.json()
  const currentItem: components['schemas']['Item'] = await (await page.request.get(`/api/v1/items/${item.id}`)).json()
  const received = await page.request.post('/api/v1/stock/receive', { headers: await writeContext(page, application.url, currentItem.revision), data: { item_id: item.id, target_location_id: child.id, quantity_base: 700 } })
  expect(received.status()).toBe(200)
  const writes = watchDomainWrites(page, ['/api/v1/stock'])
  const region = await openContents(page, root.id)
  const rootLink = region.getByRole('link', { name: actionName(stockContentsActions.consume, item.id, root.id) })
  const childLink = region.getByRole('link', { name: actionName(stockContentsActions.consume, item.id, child.id) })
  await expect(rootLink).toHaveAttribute('href', `/items/${item.id}/stock/consume?location=${root.id}`)
  await expect(childLink).toHaveAttribute('href', `/items/${item.id}/stock/consume?location=${child.id}`)
  await childLink.click()
  await expect(page.getByRole('combobox', { name: holdings.fields.source_location_id, exact: true })).toHaveValue(child.id)
  await page.getByLabel(new RegExp(`^${holdings.fields.quantity_base}`)).fill('200')
  await page.getByRole('button', { name: holdings.review, exact: true }).click()
  const dialog = page.getByRole('alertdialog')
  await expect(dialog).toContainText('CHILD-STOCK')
  expect(writes).toEqual([])
  await dialog.getByRole('button', { name: holdings.confirms.consume, exact: true }).click()
  await expect(page.getByText(holdings.done, { exact: true })).toBeVisible()
  const response = await page.request.get(`/api/v1/inventory?item_id=${item.id}`)
  expect(response.status()).toBe(200)
  const rows: components['schemas']['StockList'] = await response.json()
  expect(rows.data.find((row) => row.location_id === root.id)?.quantity_base).toBe(1500)
  expect(rows.data.find((row) => row.location_id === child.id)?.quantity_base).toBe(500)
  expect(writes.map((write) => [write.method, write.path])).toEqual([['POST', '/api/v1/stock/consume']])
})

test('rereads the current source and blocks an outflow after its balance becomes zero', async ({ page, application }) => {
  await provision(page, application)
  const { source, item } = await fixture(page, application.url)
  const region = await openContents(page, source.id)
  const link = region.getByRole('link', { name: actionName(stockContentsActions.consume, item.id, source.id) })
  await expect(link).toBeVisible()
  const current: components['schemas']['Item'] = await (await page.request.get(`/api/v1/items/${item.id}`)).json()
  const depleted = await page.request.post('/api/v1/stock/consume', { headers: await writeContext(page, application.url, current.revision), data: { item_id: item.id, source_location_id: source.id, quantity_base: 1500 } })
  expect(depleted.status()).toBe(200)
  const writes = watchDomainWrites(page, ['/api/v1/stock'])
  await link.click()
  await expect(page.getByText(holdings.unavailable, { exact: true })).toBeVisible()
  await expect(page.getByRole('button', { name: holdings.review, exact: true })).toBeDisabled()
  expect(writes).toEqual([])
})

test('requires a current session without forwarding a quantity or location label', async ({ page, application }) => {
  await provision(page, application)
  const { source, item } = await fixture(page, application.url)
  const region = await openContents(page, source.id)
  const link = region.getByRole('link', { name: actionName(stockContentsActions.consume, item.id, source.id) })
  await expect(link).toBeVisible()
  expect((await page.request.post('/api/v1/auth/logout', { headers: await writeContext(page, application.url) })).status()).toBe(200)
  const writes = watchDomainWrites(page, ['/api/v1/stock'])
  await link.click()
  await expect(page).toHaveURL(/\/login$/)
  const state = (await page.evaluate(() => history.state)).usr
  expect(state.returnTo).toBe(`/items/${item.id}/stock/consume?location=${source.id}`)
  expect(JSON.stringify(state)).not.toContain('SOURCE-STOCK')
  expect(state).not.toHaveProperty('quantity_base')
  expect(state).not.toHaveProperty('idempotencyKey')
  expect(writes).toEqual([])
})

test('shows zero Stock without offering consume or transfer shortcuts', async ({ page, application }) => {
  await provision(page, application)
  const { source, item } = await fixture(page, application.url, 0)
  const writes = watchDomainWrites(page, ['/api/v1/stock'])
  const region = await openContents(page, source.id)
  await expect(region.getByText(location.contentsZero)).toBeVisible()
  await expect(region.getByRole('link', { name: actionName(stockContentsActions.consume, item.id, source.id) })).toHaveCount(0)
  await expect(region.getByRole('link', { name: actionName(stockContentsActions.transfer, item.id, source.id) })).toHaveCount(0)
  await region.getByRole('link', { name: actionName(stockContentsActions.holdings, item.id, source.id) }).click()
  await expect(page.getByText('0 "g"', { exact: true })).toBeVisible()
  expect(writes).toEqual([])
})
