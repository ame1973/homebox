import AxeBuilder from '@axe-core/playwright'
import type { Page } from '@playwright/test'
import type { components } from '../../src/lib/api/schema.d.ts'
import { unitContentsActions } from '../../src/features/locations/unit-contents-messages.ts'
import { messages } from '../../src/lib/messages.ts'
import { quoteExactText } from '../../src/lib/text-literal.ts'
import { test, expect } from './auth-fixture.ts'
import { noOverflow, provision, watchDomainWrites, writeContext } from './domain-helpers.ts'

const location = messages.locations, holdings = messages.holdings
type Location = components['schemas']['Location']
type Item = components['schemas']['Item']
type Unit = components['schemas']['Unit']
test.use({ trace: 'off', screenshot: 'off', video: 'off' })

async function createLocation(page: Page, origin: string, code: string, parent?: Location): Promise<Location> {
  const response = await page.request.post('/api/v1/locations', {
    headers: await writeContext(page, origin, parent?.revision),
    data: { name: `Fixture ${code}`, code, ...(parent ? { parent_id: parent.id } : {}) },
  })
  expect(response.status()).toBe(200)
  return response.json()
}

async function fixture(page: Page, origin: string) {
  const root = await createLocation(page, origin, 'ROOT-UNIT')
  const child = await createLocation(page, origin, 'CHILD-UNIT', root)
  const target = await createLocation(page, origin, 'TARGET-UNIT')
  const itemReply = await page.request.post('/api/v1/items', { headers: await writeContext(page, origin), data: { name: 'Recorded individual', tracking_mode: 'individual' } })
  expect(itemReply.status()).toBe(200)
  const item: Item = await itemReply.json()
  const unitReply = await page.request.post(`/api/v1/items/${item.id}/units`, { headers: await writeContext(page, origin, item.revision), data: { location_id: child.id } })
  expect(unitReply.status()).toBe(200)
  const unit: Unit = await unitReply.json()
  return { root, child, target, item, unit }
}

function moveName(unitID: string, locationID: string) {
  return `${unitContentsActions.move}：${unitContentsActions.unit} ${quoteExactText(unitID)}；${unitContentsActions.location} ${quoteExactText(locationID)}`
}

async function openContents(page: Page, locationID: string) {
  await page.goto(`/locations/${locationID}`)
  const region = page.getByRole('region', { name: location.contentsTitle, exact: true })
  const button = region.getByRole('button', { name: location.contentsOpen })
  await expect(button).toHaveAttribute('aria-disabled', 'false')
  await button.click()
  await expect(region.getByText(location.contentsUnits, { exact: true })).toBeVisible()
  return region
}

async function unitAt(page: Page, unitID: string): Promise<Unit> {
  const response = await page.request.get(`/api/v1/units/${unitID}`)
  expect(response.status()).toBe(200)
  return response.json()
}

test('moves the exact descendant Unit only after reviewing current paths', async ({ page, application }) => {
  await provision(page, application)
  const { root, child, target, unit } = await fixture(page, application.url)
  const writes = watchDomainWrites(page, ['/api/v1/items', '/api/v1/locations', '/api/v1/stock', '/api/v1/units'])
  await page.setViewportSize({ width: 320, height: 568 })
  const region = await openContents(page, root.id)
  const link = region.getByRole('link', { name: moveName(unit.id, child.id) })
  await expect(link).toHaveAttribute('href', `/units/${unit.id}/move`)
  await page.locator('html').evaluate((element) => { element.style.fontSize = '200%' })
  await noOverflow(page)
  expect((await new AxeBuilder({ page }).withTags(['wcag2a', 'wcag2aa', 'wcag21aa', 'wcag22aa']).analyze()).violations).toEqual([])
  await link.click()
  await expect(page).toHaveURL(new RegExp(`/units/${unit.id}/move$`))
  const destination = page.getByRole('combobox', { name: holdings.fields.target_location_id, exact: true })
  await expect(destination).toHaveValue(child.id)
  await destination.selectOption(target.id)
  expect(writes).toEqual([])
  await page.getByRole('button', { name: holdings.review, exact: true }).click()
  const dialog = page.getByRole('alertdialog')
  await expect(dialog).toContainText('CHILD-UNIT')
  await expect(dialog).toContainText('TARGET-UNIT')
  expect(writes).toEqual([])
  await dialog.getByRole('button', { name: holdings.confirmMove, exact: true }).click()
  await expect(page.getByText(holdings.done, { exact: true })).toBeVisible()
  expect(await unitAt(page, unit.id)).toMatchObject({ id: unit.id, location_id: target.id, revision: unit.revision + 1 })
  expect(writes.map((write) => [write.method, write.path, write.proof])).toEqual([['POST', `/api/v1/units/${unit.id}/move`, `"${unit.revision}"`]])
  expect(writes[0]?.key).toBeTruthy()
  expect(JSON.parse(writes[0]?.body ?? '{}')).toEqual({ target_location_id: target.id })
  await page.reload()
  await expect(page.getByText('TARGET-UNIT', { exact: false }).first()).toBeVisible()
})

test('rereads a Unit moved since the location list before reviewing another move', async ({ page, application }) => {
  await provision(page, application)
  const { root, child, target, unit } = await fixture(page, application.url)
  const region = await openContents(page, root.id)
  const link = region.getByRole('link', { name: moveName(unit.id, child.id) })
  await expect(link).toBeVisible()
  const moved = await page.request.post(`/api/v1/units/${unit.id}/move`, { headers: await writeContext(page, application.url, unit.revision), data: { target_location_id: root.id } })
  expect(moved.status()).toBe(200)
  const writes = watchDomainWrites(page, ['/api/v1/units'])
  await link.click()
  const destination = page.getByRole('combobox', { name: holdings.fields.target_location_id, exact: true })
  await expect(destination).toHaveValue(root.id)
  await destination.selectOption(target.id)
  expect(writes).toEqual([])
  await page.getByRole('button', { name: holdings.review, exact: true }).click()
  const dialog = page.getByRole('alertdialog')
  await expect(dialog).toContainText('ROOT-UNIT')
  await expect(dialog).toContainText('TARGET-UNIT')
  expect(writes).toEqual([])
  await dialog.getByRole('button', { name: holdings.confirmMove, exact: true }).click()
  await expect(page.getByText(holdings.done, { exact: true })).toBeVisible()
  expect(await unitAt(page, unit.id)).toMatchObject({ location_id: target.id, revision: unit.revision + 2 })
  expect(writes.map((write) => [write.path, write.proof])).toEqual([[`/api/v1/units/${unit.id}/move`, `"${unit.revision + 1}"`]])
})

test('rejects a Unit disposed after the location page was read without a move write', async ({ page, application }) => {
  await provision(page, application)
  const { root, child, target, unit } = await fixture(page, application.url)
  const region = await openContents(page, root.id)
  const link = region.getByRole('link', { name: moveName(unit.id, child.id) })
  const disposed = await page.request.post(`/api/v1/units/${unit.id}/status`, { headers: await writeContext(page, application.url, unit.revision), data: { status: 'disposed', disposal_kind: 'recycled' } })
  expect(disposed.status()).toBe(200)
  const writes = watchDomainWrites(page, ['/api/v1/units'])
  await link.click()
  await expect(page.getByText(holdings.disposedHelp, { exact: true })).toBeVisible()
  await page.getByRole('combobox', { name: holdings.fields.target_location_id, exact: true }).selectOption(target.id)
  await page.getByRole('button', { name: holdings.review, exact: true }).click()
  await expect(page.getByText(holdings.disposedError, { exact: true })).toBeVisible()
  await expect(page.getByRole('alertdialog')).toHaveCount(0)
  expect(writes).toEqual([])
  expect(await unitAt(page, unit.id)).toMatchObject({ status: 'disposed', location_id: child.id })
})

test('shows retained disposed Units without a move shortcut', async ({ page, application }) => {
  await provision(page, application)
  const { root, child, unit } = await fixture(page, application.url)
  const disposed = await page.request.post(`/api/v1/units/${unit.id}/status`, { headers: await writeContext(page, application.url, unit.revision), data: { status: 'disposed', disposal_kind: 'recycled' } })
  expect(disposed.status()).toBe(200)
  const writes = watchDomainWrites(page, ['/api/v1/units'])
  const region = await openContents(page, root.id)
  await expect(region.getByText(holdings.statuses.disposed, { exact: true })).toBeVisible()
  await expect(region.getByRole('link', { name: moveName(unit.id, child.id) })).toHaveCount(0)
  await expect(region.getByRole('link', { name: `${location.contentsUnitLink}：${quoteExactText(unit.id)}` })).toHaveAttribute('href', `/units/${unit.id}`)
  expect(writes).toEqual([])
})

test('requires a current session and carries no location or command state into login', async ({ page, application }) => {
  await provision(page, application)
  const { root, child, unit } = await fixture(page, application.url)
  const region = await openContents(page, root.id)
  const link = region.getByRole('link', { name: moveName(unit.id, child.id) })
  await expect(link).toBeVisible()
  expect((await page.request.post('/api/v1/auth/logout', { headers: await writeContext(page, application.url) })).status()).toBe(200)
  const writes = watchDomainWrites(page, ['/api/v1/units'])
  await link.click()
  await expect(page).toHaveURL(/\/login$/)
  const state = (await page.evaluate(() => history.state)).usr
  expect(state.returnTo).toBe(`/units/${unit.id}/move`)
  expect(JSON.stringify(state)).not.toContain('CHILD-UNIT')
  expect(JSON.stringify(state)).not.toContain(child.id)
  expect(state).not.toHaveProperty('idempotencyKey')
  expect(writes).toEqual([])
})
