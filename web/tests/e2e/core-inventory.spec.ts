import type { Page, Request } from '@playwright/test'
import { messages } from '../../src/lib/messages.ts'
import { test, expect, type Application } from './auth-fixture.ts'
import { runInBootstrapWindow } from './bootstrap-clock.ts'
import { noOverflow, watchDomainWrites } from './domain-helpers.ts'

// Use the actual browser forms throughout. Never record credentials or cookies.
test.use({ trace: 'off', screenshot: 'off', video: 'off' })
const { auth, catalog, locations, holdings } = messages
const field = (page: Page, label: string) => page.getByLabel(new RegExp(`^${label}`))
const link = (page: Page, name: string) => page.getByRole('link', { name, exact: true })
const button = (page: Page, name: string) => page.getByRole('button', { name, exact: true })
const currentID = (page: Page) => new URL(page.url()).pathname.split('/').at(-1)!

async function login(page: Page, password: string) {
  await field(page, auth.username).fill('owner')
  await field(page, auth.password).fill(password)
  await button(page, auth.login).click()
  await expect(page.getByRole('heading', { name: auth.passwordHeading, exact: true })).toBeVisible()
}

async function setUpOwner(page: Page, application: Application) {
  const initial = crypto.randomUUID(), replacement = crypto.randomUUID()
  await link(page, auth.firstTime).click()
  await expect(page).toHaveURL(`${application.url}/setup`)
  await field(page, auth.bootstrap).fill(application.bootstrapToken)
  await field(page, auth.username).fill('owner')
  await field(page, auth.password).fill(initial)
  await field(page, auth.confirmation).fill(initial)
  await runInBootstrapWindow(application.bootstrapExpiresAt, () => button(page, auth.setup).click())
  await expect(page.getByText(auth.setupDone, { exact: true })).toBeVisible()
  await login(page, initial)
  await expect(page.getByText(auth.mandatory, { exact: true })).toBeVisible()
  await field(page, auth.oldPassword).fill(initial)
  await field(page, auth.newPassword).fill(replacement)
  await field(page, auth.confirmation).fill(replacement)
  await button(page, auth.changePassword).click()
  await expect(page.getByText(auth.passwordDone, { exact: true })).toBeVisible()
  await login(page, replacement)
  return replacement
}

async function review(page: Page, labels: typeof locations | typeof catalog | typeof holdings, action: string) {
  await button(page, labels.review).click()
  const dialog = page.getByRole('alertdialog')
  await expect(dialog.getByRole('heading', { name: labels.reviewTitle, exact: true })).toBeVisible()
  await dialog.getByRole('button', { name: action, exact: true }).click()
  await expect(page.getByText(labels.done, { exact: true })).toBeVisible()
  await expect(dialog).toHaveCount(0)
}

async function createPlace(page: Page, kind: 'room' | 'box', name: string) {
  await link(page, kind === 'room' ? locations.create : locations.createChild).click()
  await field(page, locations.name).fill(name)
  await field(page, locations.code).fill(kind.toUpperCase())
  await field(page, locations.kind).selectOption(kind)
  await review(page, locations, locations.confirmCreate)
  await expect(page.getByRole('heading', { level: 1, name, exact: true })).toBeVisible()
  await expect(page.getByText(locations.summaryDirectUnits, { exact: true })).toBeVisible()
  return currentID(page)
}

for (const quantity of [false, true]) {
  test(`sets up, places, moves and reopens ${quantity ? 'Stock' : 'a Unit'} after a real server restart`, async ({ page, application }) => {
    test.setTimeout(100_000)
    // Check the public entry separately from the existing setup-to-move budget.
    const entryRequests: string[] = []
    const recordEntry = (request: Request) => {
      const url = new URL(request.url())
      if (url.pathname.startsWith('/api/')) entryRequests.push(`${request.method()} ${url.pathname}${url.search}`)
    }
    page.on('request', recordEntry)
    await page.goto('/')
    await expect(page.getByText(messages.connection.ok, { exact: true })).toBeVisible()
    await expect(link(page, auth.firstTime)).toHaveAttribute('href', '/setup')
    await noOverflow(page)
    page.off('request', recordEntry)
    expect(entryRequests).toEqual(['GET /api/v1/health/live'])
    let retryAt = 0, requests = 0
    page.on('request', (request) => {
      if (new URL(request.url()).pathname.startsWith('/api/v1/')) requests++
    })
    page.on('response', (response) => {
      if (response.status() !== 429 || response.request().method() !== 'GET') return
      const seconds = Number(response.headers()['retry-after'])
      if (Number.isInteger(seconds) && seconds > 0 && seconds <= 60) retryAt = Math.max(retryAt, Date.now() + seconds * 1000)
    })
    async function refreshAfterLimit() {
      await expect(page.getByText(new RegExp(`^${auth.seconds}`)).first()).toBeVisible()
      await new Promise((resolve) => setTimeout(resolve, Math.max(0, retryAt - Date.now())))
      retryAt = 0
      await button(page, holdings.refresh).click()
      await expect(button(page, holdings.refresh)).toBeEnabled()
      await expect(page.getByText(new RegExp(`^${auth.seconds}`))).toHaveCount(0)
    }
    const password = await setUpOwner(page, application)
    const writes = watchDomainWrites(page, ['/api/v1/locations', '/api/v1/items', '/api/v1/units', '/api/v1/stock'])
    await link(page, locations.nav).click()
    const room = await createPlace(page, 'room', '書房')
    const box = await createPlace(page, 'box', '收納箱')
    expect(JSON.parse(writes[1]!.body!).parent_id).toBe(room)
    // Cover the direct Location shortcut as well as the regular catalog path.
    if (!quantity) {
      await link(page, catalog.nav).click()
      await expect(button(page, catalog.refresh)).toBeEnabled()
    }
    await link(page, catalog.create).click()
    await expect(page).toHaveURL(`${application.url}/items/new`)
    if (quantity) expect(await page.evaluate(() => history.state.usr)).toBeFalsy()
    const name = quantity ? '測試咖啡豆' : '測試相機'
    await field(page, catalog.fields.name).fill(name)
    if (quantity) {
      await field(page, catalog.fields.tracking_mode).selectOption('quantity')
      await field(page, catalog.fields.unit_code).fill('kg')
      await field(page, catalog.fields.base_unit).fill('g')
      await field(page, catalog.fields.scale_factor).fill('1000')
    }
    await review(page, catalog, catalog.confirmCreate)
    const place = link(page, quantity ? holdings.actions.receive : holdings.createUnit)
    await expect(place).toBeVisible()
    const item = currentID(page)
    await expect(place).toHaveAttribute('href', `/items/${item}/${quantity ? 'stock/receive' : 'units/new'}`)
    await noOverflow(page)
    await place.click()
    const destination = page.getByRole('combobox', { name: quantity ? holdings.fields.target_location_id : holdings.fields.location_id, exact: true })
    await expect(destination).toHaveValue('')
    expect(writes).toHaveLength(3)
    await destination.selectOption(box)
    if (quantity) await field(page, holdings.fields.quantity_base).fill('1500')
    await review(page, holdings, quantity ? holdings.confirms.receive : holdings.confirmCreate)
    expect(writes[3]?.proof).toBe('"1"')
    const unit = quantity ? undefined : currentID(page)
    await link(page, quantity ? holdings.actions.transfer : holdings.moveUnit).click()
    await page.getByRole('combobox', { name: holdings.fields.target_location_id, exact: true }).selectOption(room)
    if (quantity) await field(page, holdings.fields.quantity_base).fill('500')
    // Rapid setup through movement can exhaust the real one-minute read
    // window. Respect Retry-After and explicitly refresh, never retry a write.
    await expect(button(page, holdings.refresh)).toBeEnabled()
    // The Location shortcut skips four catalog-list requests, not the
    // destination session check or the aggregate reads around holdings.
    expect(requests).toBeLessThanOrEqual(quantity ? 54 : 58)
    if (retryAt) {
      await expect(button(page, holdings.review)).toBeDisabled()
      await refreshAfterLimit()
      expect(writes).toHaveLength(4)
      await expect(button(page, holdings.review)).toBeEnabled()
      await expect(page.getByRole('combobox', { name: holdings.fields.target_location_id, exact: true })).toHaveValue(room)
      if (quantity) await expect(field(page, holdings.fields.quantity_base)).toHaveValue('500')
    }
    await review(page, holdings, quantity ? holdings.confirms.transfer : holdings.confirmMove)
    expect(writes[4]?.proof).toBe(quantity ? '"2"' : '"1"')
    expect(writes).toHaveLength(5)

    // The move can now commit before the read limit is reached. Verify the
    // destination independently, including when its final read is throttled.
    await expect(button(page, holdings.refresh)).toBeEnabled()
    if (retryAt) await refreshAfterLimit()
    await expect(page.getByText(quantity ? '500 "g"' : '"書房"', { exact: true })).toBeVisible()
    expect(writes).toHaveLength(5)
    const beforeAccount = requests
    await link(page, messages.app.account).click()
    await expect(button(page, auth.logout)).toBeEnabled()
    expect(requests - beforeAccount).toBe(1)
    await button(page, auth.logout).click()
    await page.getByRole('alertdialog').getByRole('button', { name: auth.logout, exact: true }).click()
    await expect(page.getByText(auth.logoutDone)).toBeVisible()
    // A rapid journey can still throttle the signed-out login page's GET.
    // It must preserve the confirmed logout and offer an explicit recheck.
    await expect(page.getByText(auth.checking, { exact: true })).toHaveCount(0)
    if (retryAt) {
      await expect(button(page, auth.checkAgain)).toBeEnabled()
      await expect(page.getByText(new RegExp(`^${auth.seconds}`))).toBeVisible()
      await expect(page.getByText(auth.logoutDone)).toBeVisible()
    }
    await page.goto('about:blank')
    await application.restart()
    await page.goto('/')
    await link(page, auth.login).click()
    await expect(page).toHaveURL(`${application.url}/login`)
    await login(page, password)
    await link(page, catalog.nav).click()
    await page.getByRole('searchbox', { name: catalog.search, exact: true }).fill(name)
    await button(page, catalog.apply).click()
    await expect(page).toHaveURL(/\bq=/)
    const collection = quantity ? holdings.stock : holdings.units
    await link(page, `${collection}：${JSON.stringify(item)}`).click()
    await expect(page.getByRole('heading', { name: collection, exact: true })).toBeVisible()
    if (quantity) {
      for (const [location, balance] of [['書房', '500'], ['收納箱', '1,000']] as const) {
        const row = page.getByRole('listitem').filter({ has: page.getByRole('heading', { name: JSON.stringify(location), exact: true }) })
        await expect(row.getByText(`${balance} "g"`, { exact: true })).toBeVisible()
      }
    } else {
      const row = page.getByRole('listitem').filter({ has: page.locator(`a[href="/units/${unit}"]`) })
      await expect(row.getByText(`${holdings.fields.location_id}："書房"`, { exact: true })).toBeVisible()
    }
    expect(writes).toHaveLength(5)
    await noOverflow(page)
  })
}
