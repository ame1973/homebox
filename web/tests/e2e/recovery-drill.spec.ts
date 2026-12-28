import type { Page } from '@playwright/test'
import { messages } from '../../src/lib/messages.ts'
import { test, expect } from './auth-fixture.ts'
import { noOverflow, provision, watchDomainWrites, writeContext } from './domain-helpers.ts'

// Requires the host CLI and GnuPG. Do not capture credentials, sessions or keys.
test.skip(process.env.HOMEBOX_TEST_ARCHIVE_CLI !== '1', 'Opt in to the local encrypted recovery drill')
test.use({ trace: 'off', screenshot: 'off', video: 'off' })
const { auth, holdings } = messages
const button = (page: Page, name: string) => page.getByRole('button', { name, exact: true })

async function login(page: Page, password: string) {
  await page.goto('/login')
  await page.getByLabel(new RegExp(`^${auth.username}`)).fill('owner')
  await page.getByLabel(new RegExp(`^${auth.password}`)).fill(password)
  await button(page, auth.login).click()
  await expect(button(page, auth.logout)).toBeVisible()
}

async function dataset(page: Page) {
  const response = await page.request.get('/api/v1/sync/status')
  expect(response.status()).toBe(200)
  const result = await response.json()
  const epoch: unknown = result.dataset_epoch, instance: unknown = result.server_instance_id
  if (typeof epoch !== 'string' || !epoch || typeof instance !== 'string' || !instance) throw new Error('Missing recovery identifiers')
  return { epoch, instance }
}

async function confirmMove(page: Page, target: string, action: string) {
  await page.getByRole('combobox', { name: holdings.fields.target_location_id, exact: true }).selectOption(target)
  await button(page, holdings.review).click()
  const review = page.getByRole('alertdialog')
  await expect(review).toContainText('書房')
  await review.getByRole('button', { name: action, exact: true }).click()
  await expect(page.getByText(holdings.done, { exact: true })).toBeVisible()
  await expect(review).toHaveCount(0)
}

test('rejects the old session and persists reviewed moves on the prepared drill after restart', async ({ page, application }) => {
  test.setTimeout(90_000)
  const password = await provision(page, application)
  async function seed(path: string, data: object, revision?: number) {
    const response = await page.request.post(`/api/v1/${path}`, { headers: await writeContext(page, application.url, revision), data })
    expect(response.status()).toBe(200)
    return response.json() as Promise<{ id: string; revision: number }>
  }
  const room = await seed('locations', { name: '書房', code: 'ROOM' })
  const box = await seed('locations', { name: '收納箱', code: 'BOX', parent_id: room.id }, room.revision)
  const camera = await seed('items', { name: '相機' })
  const unit = await seed(`items/${camera.id}/units`, { location_id: box.id }, camera.revision)
  const beans = await seed('items', { name: '咖啡豆', tracking_mode: 'quantity', unit_code: 'kg', base_unit: 'g', scale_factor: 1000 })
  await seed('stock/receive', { item_id: beans.id, target_location_id: box.id, quantity_base: 1500 }, beans.revision)
  const before = await dataset(page)
  const unitPath = `/units/${unit.id}`, stockPath = `/items/${beans.id}/holdings`
  expect((await page.request.get(`/api/v1${unitPath}`)).status()).toBe(200)

  // No logout or cookie clearing: the pre-backup session must fail on the same origin.
  const verifyCheckpoint = await application.restartFromArchive()
  expect((await page.request.get('/api/v1/auth/me')).status()).toBe(401)
  expect((await page.request.get(`/api/v1${unitPath}`)).status()).toBe(401)
  const writes = watchDomainWrites(page, ['/api/v1/units', '/api/v1/stock', '/api/v1/items', '/api/v1/locations'])
  await login(page, password)
  const restored = await dataset(page)
  expect(restored.epoch !== before.epoch && restored.instance === before.instance).toBe(true)
  await page.goto(unitPath)
  await expect(page.getByText('"收納箱"', { exact: true })).toBeVisible()
  await page.getByRole('link', { name: holdings.moveUnit, exact: true }).click()
  expect(writes).toHaveLength(0)
  await confirmMove(page, room.id, holdings.confirmMove)
  await expect(page.getByText('"書房"', { exact: true })).toBeVisible()
  await page.goto(stockPath)
  await expect(page.getByText('1,500 "g"', { exact: true })).toBeVisible()
  await page.getByRole('link', { name: holdings.actions.transfer, exact: true }).click()
  await page.getByLabel(new RegExp(`^${holdings.fields.quantity_base}`)).fill('500')
  expect(writes).toHaveLength(1)
  await confirmMove(page, room.id, holdings.confirms.transfer)
  await expect(page.getByText('500 "g"', { exact: true })).toBeVisible()
  expect(writes.map(({ path, proof }) => [path, proof])).toEqual([[`/api/v1${unitPath}/move`, '"1"'], ['/api/v1/stock/transfer', '"2"']])
  verifyCheckpoint()

  await page.getByRole('link', { name: messages.app.account, exact: true }).click()
  await button(page, auth.logout).click()
  await page.getByRole('alertdialog').getByRole('button', { name: auth.logout, exact: true }).click()
  await expect(page.getByText(auth.logoutDone)).toBeVisible()
  await page.goto('about:blank')
  await application.restart()
  await login(page, password)
  const reopened = await dataset(page)
  expect(reopened.epoch === restored.epoch && reopened.instance === restored.instance).toBe(true)
  await page.goto(unitPath)
  await expect(page.getByText('"書房"', { exact: true })).toBeVisible()
  await page.goto(stockPath)
  for (const [location, amount] of [['書房', '500'], ['收納箱', '1,000']] as const) {
    const row = page.getByRole('listitem').filter({ has: page.getByRole('heading', { name: JSON.stringify(location), exact: true }) })
    await expect(row.getByText(`${amount} "g"`, { exact: true })).toBeVisible()
  }
  expect(writes).toHaveLength(2)
  await noOverflow(page)
  verifyCheckpoint()
})
