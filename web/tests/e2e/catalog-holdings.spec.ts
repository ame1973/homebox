import AxeBuilder from '@axe-core/playwright'
import type { Page } from '@playwright/test'
import type { components } from '../../src/lib/api/schema.d.ts'
import { messages } from '../../src/lib/messages.ts'
import { test, expect } from './auth-fixture.ts'
import { noOverflow, provision, watchDomainWrites, writeContext } from './domain-helpers.ts'

const text = messages.catalog, holdings = messages.holdings
type Item = components['schemas']['Item']
type Location = components['schemas']['Location']

test.use({ trace: 'off', screenshot: 'off', video: 'off' })

async function seed(page: Page, origin: string, quantity: boolean) {
  const response = await page.request.post('/api/v1/items', { headers: await writeContext(page, origin), data: {
    name: 'Shared fixture', ...(quantity ? { tracking_mode: 'quantity', unit_code: 'kg', base_unit: 'g', scale_factor: 1000 } : {}),
  } })
  expect(response.status()).toBe(200)
  return await response.json() as Item
}

for (const quantity of [false, true]) {
  test(`opens fresh ${quantity ? 'Stock' : 'Unit'} placement from same-name catalog results and returns to the filter`, async ({ page, application }) => {
    await provision(page, application)
    const { url } = application
    const location = await page.request.post('/api/v1/locations', { headers: await writeContext(page, url), data: { name: 'Fixture shelf', code: 'SHELF' } })
    expect(location.status()).toBe(200)
    const shelf: Location = await location.json()
    const item = await seed(page, url, quantity)
    await seed(page, url, !quantity)
    const lookups: string[] = []
    page.on('request', (request) => {
      const path = new URL(request.url()).pathname
      if (request.method() === 'GET' && /^\/api\/v1\/(inventory|items\/[^/]+\/units)$/.test(path)) lookups.push(path)
    })
    await page.goto('/items')
    await page.getByRole('searchbox', { name: text.search, exact: true }).fill('Shared')
    await page.getByRole('button', { name: text.apply, exact: true }).click()
    await expect(page).toHaveURL(/\bq=Shared\b/)
    const list = page.url()
    const label = quantity ? holdings.stock : holdings.units
    const link = page.getByRole('link', { name: `${label}：${JSON.stringify(item.id)}`, exact: true })
    await expect(link).toHaveAttribute('href', `/items/${item.id}/holdings`)
    await expect(link).toHaveAccessibleDescription(item.name)
    await noOverflow(page)
    expect((await new AxeBuilder({ page }).withTags(['wcag2a', 'wcag2aa', 'wcag21aa', 'wcag22aa']).analyze()).violations).toEqual([])
    expect(lookups).toEqual([])

    // The placement did not exist when the catalog was read.
    const headers = await writeContext(page, url, item.revision)
    const created = quantity
      ? await page.request.post('/api/v1/stock/receive', { headers, data: { item_id: item.id, target_location_id: shelf.id, quantity_base: 1500 } })
      : await page.request.post(`/api/v1/items/${item.id}/units`, { headers, data: { location_id: shelf.id } })
    expect(created.status()).toBe(200)
    const writes = watchDomainWrites(page, ['/api/v1/items', '/api/v1/units', '/api/v1/stock'])
    await link.click()
    await expect(page).toHaveURL(`${url}/items/${item.id}/holdings`)
    await expect(page.getByRole('heading', { name: label, exact: true })).toBeVisible()
    await expect(page.getByText(quantity ? JSON.stringify(shelf.name) : `${holdings.fields.location_id}：${JSON.stringify(shelf.name)}`, { exact: true })).toBeVisible()
    if (quantity) await expect(page.getByText('1,500 "g"', { exact: true })).toBeVisible()
    expect(lookups).toContain(quantity ? '/api/v1/inventory' : `/api/v1/items/${item.id}/units`)
    await page.getByRole('link', { name: text.back, exact: true }).click()
    await expect(page).toHaveURL(list)
    await expect(link).toBeVisible()
    expect(writes).toEqual([])
  })
}

test('preserves a visited signed page and its previous-page control', async ({ page, application }) => {
  await provision(page, application)
  const items = [await seed(page, application.url, false), await seed(page, application.url, false)]
  await page.goto('/items?q=Shared&limit=1')
  const link = page.getByRole('link', { name: new RegExp(`^${holdings.units}：`) })
  await expect(link).toBeVisible()
  const first = await link.getAttribute('href')
  await page.getByRole('button', { name: text.nextPage, exact: true }).click()
  await expect(page).toHaveURL(/cursor=/)
  const secondPage = page.url()
  const routes = items.map(({ id }) => `/items/${id}/holdings`)
  expect(routes).toContain(first)
  await expect(link).toHaveAttribute('href', routes.find((route) => route !== first)!)
  await link.click()
  await expect(page.getByRole('heading', { name: holdings.emptyUnits, exact: true })).toBeVisible()
  await page.getByRole('link', { name: text.back, exact: true }).click()
  await expect(page).toHaveURL(secondPage)
  await page.getByRole('button', { name: text.previousPage, exact: true }).click()
  await expect(link).toHaveAttribute('href', first!)
})

test('removes catalog filters and holdings links on cross-tab logout', async ({ page, context, application }) => {
  await provision(page, application)
  const item = await seed(page, application.url, false)
  await page.goto('/items?q=Shared')
  await expect(page.getByText(item.name, { exact: true })).toBeVisible()
  await expect(page.getByRole('link', { name: `${messages.media.nav}：${JSON.stringify(item.id)}`, exact: true })).toBeVisible()
  const other = await context.newPage()
  try {
    await other.goto('/settings/account')
    await other.getByRole('button', { name: messages.auth.logout, exact: true }).click()
    await other.getByRole('alertdialog').getByRole('button', { name: messages.auth.logout, exact: true }).click()
    await expect(other.getByText(messages.auth.logoutDone)).toBeVisible()
  } finally { await other.close() }
  await expect(page.getByText(messages.owned.sessionClearedHelp)).toBeVisible()
  await expect(page.locator('body')).not.toContainText(item.name)
  await expect(page.locator('body')).not.toContainText(item.id)
  await expect(page.locator('a[href$="/holdings"],a[href^="/photos?"],input[type="search"]')).toHaveCount(0)
  await page.getByRole('link', { name: messages.scan.signIn }).click()
  await expect(page).toHaveURL(/\/login$/)
  expect((await page.evaluate(() => history.state)).usr.returnTo).toBe('/items')
})
