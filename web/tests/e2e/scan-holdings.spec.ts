import AxeBuilder from '@axe-core/playwright'
import type { Page } from '@playwright/test'
import type { components } from '../../src/lib/api/schema.d.ts'
import { messages } from '../../src/lib/messages.ts'
import { unitLookup } from '../../src/features/scan/unit-lookup-messages.ts'
import { test, expect } from './auth-fixture.ts'
import { noOverflow, provision, watchDomainWrites, writeContext } from './domain-helpers.ts'

const scan = messages.scan, holdings = messages.holdings
const barcode = '036000291452'
type Item = components['schemas']['Item']
type Location = components['schemas']['Location']

test.use({ trace: 'off', screenshot: 'off', video: 'off' })

async function createBarcodedItem(page: Page, origin: string, quantity: boolean) {
  const itemReply = await page.request.post('/api/v1/items', { headers: await writeContext(page, origin), data: {
    name: quantity ? 'Quantity scan fixture' : 'Individual scan fixture',
    ...(quantity ? { tracking_mode: 'quantity', unit_code: 'kg', base_unit: 'g', scale_factor: 1000 } : {}),
  } })
  expect(itemReply.status()).toBe(200)
  const item: Item = await itemReply.json()
  const barcodeReply = await page.request.post(`/api/v1/items/${item.id}/barcodes`, { headers: await writeContext(page, origin, item.revision), data: { symbology: 'UPC_A', raw_value: barcode } })
  expect(barcodeReply.status()).toBe(200)
  const current: Item = await (await page.request.get(`/api/v1/items/${item.id}`)).json()
  return current
}

async function createFixture(page: Page, origin: string, quantity: boolean) {
  const item = await createBarcodedItem(page, origin, quantity)
  const rootReply = await page.request.post('/api/v1/locations', { headers: await writeContext(page, origin), data: { name: 'Fixture room', code: 'SCAN-ROOM' } })
  expect(rootReply.status()).toBe(200)
  const root: Location = await rootReply.json()
  const childReply = await page.request.post('/api/v1/locations', { headers: await writeContext(page, origin, root.revision), data: { name: 'Fixture box', code: 'SCAN-BOX', parent_id: root.id } })
  expect(childReply.status()).toBe(200)
  const child: Location = await childReply.json()
  const holdingReply = quantity
    ? await page.request.post('/api/v1/stock/receive', { headers: await writeContext(page, origin, item.revision), data: { item_id: item.id, target_location_id: child.id, quantity_base: 1500 } })
    : await page.request.post(`/api/v1/items/${item.id}/units`, { headers: await writeContext(page, origin, item.revision), data: { location_id: child.id } })
  expect(holdingReply.status()).toBe(200)
  return { item, child, root }
}

test('distinguishes an asset code from a matching serial and finds the moved Unit after restart', async ({ page, application }) => {
  await provision(page, application)
  const { item, root, child } = await createFixture(page, application.url, false)
  const units = `/api/v1/items/${item.id}/units`
  const unit: components['schemas']['Unit'] = (await (await page.request.get(units)).json()).data[0]
  const current: Item = await (await page.request.get(`/api/v1/items/${item.id}`)).json()
  const siblingReply = await page.request.post(units, { headers: await writeContext(page, application.url, current.revision),
    data: { location_id: child.id, serial_number: unit.asset_code } })
  expect(siblingReply.status()).toBe(200)
  const sibling: components['schemas']['Unit'] = await siblingReply.json()
  const writes = watchDomainWrites(page, ['/api/v1/items', '/api/v1/units', '/api/v1/stock'])
  const lookups = watchDomainWrites(page, ['/api/v1/search/'])
  const open = page.getByRole('link', { name: `${scan.nativeOpenUnit}："${unit.id}"` })
  async function find() {
    await page.goto('/scan')
    await page.getByRole('button', { name: unitLookup.open }).click()
    await page.getByLabel(unitLookup.input).fill(unit.asset_code)
    await page.getByRole('button', { name: unitLookup.search }).click()
    await expect(open).toHaveAttribute('href', `/units/${unit.id}`)
    const rows = page.getByRole('region', { name: unitLookup.results }).getByRole('listitem')
    await expect(rows).toHaveCount(2)
    await expect(rows.filter({ has: open })).toContainText(unitLookup.asset)
    await expect(rows.filter({ hasText: sibling.id })).toContainText(unitLookup.serial)
    expect(await page.evaluate(() => JSON.stringify([location.href, history.state]))).not.toContain(unit.asset_code)
    await noOverflow(page)
    await open.click()
    await expect(page).toHaveURL(`${application.url}/units/${unit.id}`)
  }
  await find()
  await expect(page.getByText('"Fixture box"', { exact: true })).toBeVisible()
  await page.getByRole('link', { name: holdings.moveUnit, exact: true }).click()
  await page.getByRole('combobox', { name: holdings.fields.target_location_id }).selectOption(root.id)
  await page.getByRole('button', { name: holdings.review, exact: true }).click()
  const dialog = page.getByRole('alertdialog')
  await expect(dialog).toContainText(child.code)
  await expect(dialog).toContainText(root.code)
  expect(writes).toEqual([])
  await dialog.getByRole('button', { name: holdings.confirmMove }).click()
  await expect(page.getByText(holdings.done, { exact: true })).toBeVisible()
  await expect(page.getByText('"Fixture room"', { exact: true })).toBeVisible()
  await application.restart()
  await find()
  await expect(page.getByText('"Fixture room"', { exact: true })).toBeVisible()
  expect(writes).toHaveLength(1)
  expect(writes[0]).toMatchObject({ path: `/api/v1/units/${unit.id}/move`, proof: `"${unit.revision}"` })
  expect(lookups).toHaveLength(2)
  for (const request of lookups) {
    expect(request.path).toBe('/api/v1/search/unit-identifiers')
    expect(JSON.parse(request.body!)).toEqual({ value: unit.asset_code, limit: 20 })
  }
  expect((await (await page.request.get(`/api/v1/units/${sibling.id}`)).json()).location_id).toBe(child.id)
})

test('compares same-name locations after a Unit moves without leaving identifier results', async ({ page, application }) => {
  await provision(page, application)
  const { item, child } = await createFixture(page, application.url, false)
  const units = `/api/v1/items/${item.id}/units`
  const unit: components['schemas']['Unit'] = (await (await page.request.get(units)).json()).data[0]
  const otherReply = await page.request.post('/api/v1/locations', { headers: await writeContext(page, application.url),
    data: { name: child.name, code: 'SECOND-BOX' } })
  expect(otherReply.status()).toBe(200)
  const other: Location = await otherReply.json()
  const current: Item = await (await page.request.get(`/api/v1/items/${item.id}`)).json()
  const sibling = await page.request.post(units, { headers: await writeContext(page, application.url, current.revision),
    data: { location_id: child.id, serial_number: unit.asset_code } })
  expect(sibling.status()).toBe(200)
  const writes = watchDomainWrites(page, ['/api/v1/items', '/api/v1/locations', '/api/v1/units', '/api/v1/stock'])
  const lookups = watchDomainWrites(page, ['/api/v1/search/'])
  let trees = 0
  page.on('request', request => { if (new URL(request.url()).pathname === '/api/v1/locations/tree') trees++ })
  await page.goto('/scan')
  await page.getByRole('button', { name: unitLookup.open }).click()
  await page.getByLabel(unitLookup.input).fill(unit.asset_code)
  await page.getByRole('button', { name: unitLookup.search }).click()
  const rows = page.getByRole('region', { name: unitLookup.results }).getByRole('listitem')
  const primary = rows.filter({ hasText: unitLookup.asset }), secondary = rows.filter({ hasText: unitLookup.serial })
  await expect(primary).toContainText(child.id)
  await expect(secondary).toContainText(child.id)
  expect(trees).toBe(0)
  const moved = await page.request.post(`/api/v1/units/${unit.id}/move`, {
    headers: await writeContext(page, application.url, unit.revision), data: { target_location_id: other.id },
  })
  expect(moved.status()).toBe(200)
  await page.getByRole('button', { name: unitLookup.showPaths }).click()
  await expect(primary).toContainText(other.id)
  await expect(primary.locator('summary')).toContainText(other.code)
  await expect(secondary.locator('summary')).toContainText(child.code)
  await secondary.locator('summary').click()
  await expect(secondary.getByText('"Fixture room" ("SCAN-ROOM")', { exact: true })).toBeVisible()
  await expect(primary).not.toContainText(child.id)
  await expect(page).toHaveURL(`${application.url}/scan`)
  await noOverflow(page)
  expect(trees).toBe(1)
  expect(lookups).toHaveLength(2)
  expect(writes).toEqual([])
})

test('clears the exact Unit search and private input on cross-tab logout', async ({ page, context, application }) => {
  await provision(page, application)
  const { item } = await createFixture(page, application.url, false)
  const units = await page.request.get(`/api/v1/items/${item.id}/units`)
  const unit: components['schemas']['Unit'] = (await units.json()).data[0]
  const other = await context.newPage()
  await other.goto('/settings/account')
  await page.goto('/scan')
  await page.getByRole('button', { name: unitLookup.open }).click()
  const input = page.getByLabel(unitLookup.input)
  await input.fill(unit.asset_code)
  await page.getByRole('button', { name: unitLookup.search }).click()
  await expect(page.getByText(unitLookup.asset)).toBeVisible()
  await page.getByRole('button', { name: unitLookup.showPaths }).click()
  await page.getByText(`${holdings.selectedPath}："Fixture box" ("SCAN-BOX")`, { exact: true }).click()
  const ancestor = page.getByText('"Fixture room" ("SCAN-ROOM")', { exact: true })
  await expect(ancestor).toBeVisible()
  const photos = page.getByRole('region', { name: unitLookup.results }).locator('a[href^="/photos?"]')
  await expect(photos).toHaveCount(2)
  await page.setViewportSize({ width: 320, height: 568 })
  await page.locator('html').evaluate(element => { element.style.fontSize = '200%' })
  await noOverflow(page)
  expect((await new AxeBuilder({ page }).withTags(['wcag2a', 'wcag2aa', 'wcag21aa', 'wcag22aa']).analyze()).violations).toEqual([])
  await other.getByRole('button', { name: messages.auth.logout, exact: true }).click()
  await other.getByRole('alertdialog').getByRole('button', { name: messages.auth.logout, exact: true }).click()
  await expect(other.getByText(messages.auth.logoutDone)).toBeVisible()
  await expect(page.getByText(scan.sessionClearedHelp)).toBeVisible()
  await expect(input).toHaveCount(0)
  await expect(ancestor).toHaveCount(0)
  await expect(photos).toHaveCount(0)
  await expect(page.getByText(unitLookup.asset)).toHaveCount(0)
  await expect(page.getByText(`"${item.name}"`, { exact: true })).toHaveCount(0)
})

async function search(page: Page) {
  await page.goto('/scan')
  await page.getByRole('textbox', { name: scan.input }).fill(barcode)
  await expect(page.getByRole('button', { name: scan.search })).toBeEnabled()
  await page.getByRole('button', { name: scan.search }).click()
}

test('consumes only the selected same-name shared barcode stock and retains zero after restart', async ({ page, application }) => {
  await provision(page, application)
  const { item: sibling, child } = await createFixture(page, application.url, true)
  const item = await createBarcodedItem(page, application.url, true)
  expect(item.name).toBe(sibling.name)
  expect(item.id).not.toBe(sibling.id)
  const received = await page.request.post('/api/v1/stock/receive', {
    headers: await writeContext(page, application.url, item.revision),
    data: { item_id: item.id, target_location_id: child.id, quantity_base: 1500 },
  })
  expect(received.status()).toBe(200)
  const current: Item = await (await page.request.get(`/api/v1/items/${item.id}`)).json()
  const writes = watchDomainWrites(page, ['/api/v1/items', '/api/v1/stock', '/api/v1/locations', '/api/v1/barcodes'])
  const link = (owner: Item) => page.getByRole('link', { name: `${holdings.nav}：${JSON.stringify(owner.name)} ${JSON.stringify(owner.id)}`, exact: true })
  async function openStock(owner: Item, amount: string) {
    await search(page)
    for (const candidate of [sibling, item]) await expect(link(candidate)).toHaveAttribute('href', `/items/${candidate.id}/holdings`)
    await link(owner).click()
    await expect(page).toHaveURL(`/items/${owner.id}/holdings`)
    await expect(page.getByText(`${holdings.selectedPath}："Fixture box" ("SCAN-BOX")`, { exact: true })).toBeVisible()
    await expect(page.getByText(`${amount} "g"`, { exact: true })).toBeVisible()
    await noOverflow(page)
  }

  await openStock(item, '1,500')
  const consume = page.getByRole('link', { name: holdings.actions.consume, exact: true })
  await expect(consume).toHaveAttribute('href', `/items/${item.id}/stock/consume?location=${child.id}`)
  await consume.click()
  await expect(page.getByRole('combobox', { name: holdings.fields.source_location_id, exact: true })).toHaveValue(child.id)
  const amount = page.getByLabel(new RegExp(`^${holdings.fields.quantity_base}`))
  const review = page.getByRole('button', { name: holdings.review, exact: true })
  const dialog = page.getByRole('alertdialog')
  await amount.fill('1501')
  await review.click()
  await expect(page.getByText(holdings.insufficient, { exact: true })).toBeVisible()
  await expect(dialog).toHaveCount(0)
  expect(writes).toEqual([])

  await amount.fill('1500')
  await review.click()
  await expect(dialog).toContainText(item.id)
  await expect(dialog).not.toContainText(sibling.id)
  await expect(dialog).toContainText(`${holdings.ownerProof}${current.revision}`)
  await expect(dialog).toContainText('SCAN-BOX')
  await expect(dialog.getByText('1,500 "g"', { exact: true })).toBeVisible()
  await expect(dialog.getByText('0 "g"', { exact: true })).toBeVisible()
  const key = await dialog.getByText(holdings.requestKey).innerText()
  expect(writes).toEqual([])
  await dialog.getByRole('button', { name: holdings.confirms.consume, exact: true }).click()
  await expect(page.getByText(holdings.done, { exact: true })).toBeVisible()
  await expect(page.getByText(holdings.retainedZero, { exact: true })).toBeVisible()
  expect(writes).toHaveLength(1)
  expect(writes[0]).toMatchObject({ method: 'POST', path: '/api/v1/stock/consume', proof: JSON.stringify(String(current.revision)) })
  expect(key).toBe(`${holdings.requestKey}：${writes[0]!.key}`)
  expect(JSON.parse(writes[0]!.body!)).toEqual({ item_id: item.id, source_location_id: child.id, quantity_base: 1500, note: '' })

  await page.goto('about:blank')
  await application.restart()
  await openStock(item, '0')
  await expect(page.getByText(holdings.retainedZero, { exact: true })).toBeVisible()
  await expect(consume).toHaveCount(0)
  await expect(page.getByRole('button', { name: holdings.actions.consume, exact: true })).toBeDisabled()
  await openStock(sibling, '1,500')
  await expect(consume).toHaveAttribute('href', `/items/${sibling.id}/stock/consume?location=${child.id}`)
  expect(writes).toHaveLength(1)
})

for (const quantity of [false, true]) {
  test(`registers a leading-zero barcode, places ${quantity ? 'stock' : 'a Unit'} and finds it after restart`, async ({ page, application }) => {
    const { auth, catalog, owned } = messages
    const password = await provision(page, application)
    const room = await page.request.post('/api/v1/locations', { headers: await writeContext(page, application.url), data: { name: '書房', code: 'ROOM' } })
    expect(room.status()).toBe(200)
    const location: Location = await room.json()
    const name = quantity ? '測試咖啡豆' : '測試相機'
    const writes = watchDomainWrites(page, ['/api/v1/items', '/api/v1/barcodes', '/api/v1/units', '/api/v1/stock', '/api/v1/locations'])
    const field = (label: string) => page.getByLabel(new RegExp(`^${label}`))
    const button = (label: string) => page.getByRole('button', { name: label, exact: true })
    const dialog = page.getByRole('alertdialog')
    const confirm = (label: string) => dialog.getByRole('button', { name: label, exact: true }).click()
    await page.goto('/scan')
    await page.getByRole('combobox', { name: scan.symbology }).selectOption('UPC_A')
    await page.getByRole('textbox', { name: scan.input }).fill(barcode)
    await button(scan.search).click()
    await expect(page.getByRole('heading', { name: scan.empty })).toBeVisible()
    await button(scan.create).click()
    await field(catalog.fields.name).fill(name)
    if (quantity) {
      await field(catalog.fields.tracking_mode).selectOption('quantity')
      await field(catalog.fields.unit_code).fill('kg')
      await field(catalog.fields.base_unit).fill('g')
      await field(catalog.fields.scale_factor).fill('1000')
    }
    await button(catalog.review).click()
    await expect(dialog).toContainText(JSON.stringify(barcode))
    expect(writes).toHaveLength(0)
    await confirm(catalog.confirmCreate)
    await expect(field(owned.fields.raw_value)).toHaveValue(barcode)
    const id = new URL(page.url()).pathname.split('/')[2]!
    await button(owned.review).click()
    await expect(dialog).toContainText(JSON.stringify(barcode))
    expect(writes).toHaveLength(1)
    await confirm(owned.confirmCreate.barcodes)
    await expect(page).toHaveURL(new RegExp(`/items/${id}/barcodes$`))
    const place = page.getByRole('link', { name: quantity ? holdings.actions.receive : holdings.createUnit, exact: true })
    await expect(place).toHaveAttribute('href', `/items/${id}/${quantity ? 'stock/receive' : 'units/new'}`)
    expect(writes[1]).toMatchObject({ path: `/api/v1/items/${id}/barcodes`, proof: '"1"' })
    expect(JSON.parse(writes[1]!.body!)).toEqual({ symbology: 'UPC_A', raw_value: barcode })
    await noOverflow(page)
    await place.click()
    const destination = page.getByRole('combobox', { name: quantity ? holdings.fields.target_location_id : holdings.fields.location_id, exact: true })
    await expect(destination).toHaveValue('')
    expect(JSON.stringify(await page.evaluate(() => history.state))).not.toContain(barcode)
    await destination.selectOption(location.id)
    if (quantity) await field(holdings.fields.quantity_base).fill('1500')
    await button(holdings.review).click()
    await expect(dialog).toContainText(location.name)
    expect(writes).toHaveLength(2)
    await confirm(quantity ? holdings.confirms.receive : holdings.confirmCreate)
    await expect(page.getByText(holdings.done, { exact: true })).toBeVisible()
    expect(writes[2]).toMatchObject({ path: quantity ? '/api/v1/stock/receive' : `/api/v1/items/${id}/units`, proof: '"2"' })
    expect(writes[2]!.body).not.toContain(barcode)
    await page.getByRole('link', { name: messages.app.account, exact: true }).click()
    await button(auth.logout).click()
    await confirm(auth.logout)
    await expect(page.getByText(auth.logoutDone)).toBeVisible()
    await page.goto('about:blank')
    await application.restart()
    await page.goto('/login')
    await field(auth.username).fill('owner')
    await field(auth.password).fill(password)
    await button(auth.login).click()
    await expect(page.getByRole('heading', { name: auth.passwordHeading, exact: true })).toBeVisible()
    await search(page)
    await page.getByRole('link', { name: `${holdings.nav}：${JSON.stringify(name)} ${JSON.stringify(id)}`, exact: true }).click()
    await expect(page).toHaveURL(new RegExp(`/items/${id}/holdings$`))
    await expect(page.getByText(quantity ? JSON.stringify(location.name) : `${holdings.fields.location_id}：${JSON.stringify(location.name)}`, { exact: true })).toBeVisible()
    await expect(page.getByText(quantity ? '1,500 "g"' : holdings.statuses.stored, { exact: true })).toBeVisible()
    expect(writes).toHaveLength(3)
    await noOverflow(page)
  })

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

test('separates confirmed consumption from a throttled balance read and never repeats the write', async ({ page, application }) => {
  await provision(page, application)
  const { item, child } = await createFixture(page, application.url, true)
  const writes = watchDomainWrites(page, ['/api/v1/items', '/api/v1/stock', '/api/v1/locations'])
  await search(page)
  await page.getByRole('link', { name: `${holdings.nav}：${JSON.stringify(item.name)} ${JSON.stringify(item.id)}` }).click()
  await page.getByRole('link', { name: holdings.actions.consume, exact: true }).click()
  await expect(page.getByRole('combobox', { name: holdings.fields.source_location_id, exact: true })).toHaveValue(child.id)
  await page.getByLabel(new RegExp(`^${holdings.fields.quantity_base}`)).fill('500')
  await page.getByRole('button', { name: holdings.review, exact: true }).click()
  const dialog = page.getByRole('alertdialog')
  await expect(dialog).toContainText('1,000 "g"')
  let reads = 0
  await page.route(url => url.pathname === '/api/v1/inventory' && url.searchParams.get('item_id') === item.id, async route => {
    if (++reads > 1) return route.continue()
    await route.fulfill({ status: 429, contentType: 'application/json', headers: { 'Retry-After': '1' },
      body: JSON.stringify({ error: { code: 'RATE_LIMITED', message: 'private server detail' } }) })
  })
  await dialog.getByRole('button', { name: holdings.confirms.consume, exact: true }).click()
  await expect(page.getByText(holdings.done, { exact: true })).toBeVisible()
  const alert = page.getByRole('alert').filter({ hasText: holdings.readRate })
  await expect(alert).toContainText(`${messages.auth.seconds}1`)
  await expect(alert).toContainText(holdings.readRateHelp)
  await expect(page.locator('body')).not.toContainText('private server detail')
  await expect(page.getByText(messages.catalog.failed, { exact: true })).toHaveCount(0)
  await expect(page.getByText('1,500 "g"', { exact: true })).toHaveCount(0)
  await expect(page.getByRole('link', { name: holdings.actions.consume, exact: true })).toHaveCount(0)
  await noOverflow(page)
  await page.waitForTimeout(1100)
  expect(reads).toBe(1)
  await page.getByRole('button', { name: holdings.refresh, exact: true }).click()
  await expect(page.getByText('1,000 "g"', { exact: true })).toBeVisible()
  await expect(alert).toHaveCount(0)
  expect(reads).toBe(2)
  expect(writes).toHaveLength(1)
  expect(writes[0]).toMatchObject({ method: 'POST', path: '/api/v1/stock/consume' })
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

for (const quantity of [false, true]) {
  test(`disambiguates same-named locations and ${quantity ? 'transfers stock' : 'moves a Unit'} from a barcode result`, async ({ page, application }) => {
    await provision(page, application)
    const { item, child } = await createFixture(page, application.url, quantity)
    const firstUnits = quantity ? undefined : await page.request.get(`/api/v1/items/${item.id}/units`)
    if (firstUnits) expect(firstUnits.status()).toBe(200)
    const firstUnit: components['schemas']['Unit'] | undefined = firstUnits ? (await firstUnits.json()).data[0] : undefined
    const secondRootReply = await page.request.post('/api/v1/locations', { headers: await writeContext(page, application.url), data: { name: 'Other room', code: 'OTHER-ROOM' } })
    expect(secondRootReply.status()).toBe(200)
    const secondRoot: Location = await secondRootReply.json()
    const secondBoxReply = await page.request.post('/api/v1/locations', { headers: await writeContext(page, application.url, secondRoot.revision), data: { name: child.name, code: 'OTHER-BOX', parent_id: secondRoot.id } })
    expect(secondBoxReply.status()).toBe(200)
    const secondBox: Location = await secondBoxReply.json()
    const current: Item = await (await page.request.get(`/api/v1/items/${item.id}`)).json()
    const secondHolding = quantity
      ? await page.request.post('/api/v1/stock/receive', { headers: await writeContext(page, application.url, current.revision), data: { item_id: item.id, target_location_id: secondBox.id, quantity_base: 200 } })
      : await page.request.post(`/api/v1/items/${item.id}/units`, { headers: await writeContext(page, application.url, current.revision), data: { location_id: secondBox.id } })
    expect(secondHolding.status()).toBe(200)

    await page.setViewportSize({ width: 320, height: 568 })
    await search(page)
    await page.getByRole('link', { name: `${holdings.nav}：${JSON.stringify(item.name)} ${JSON.stringify(item.id)}` }).click()
    const firstSummary = `${holdings.selectedPath}："Fixture box" ("SCAN-BOX")`
    const secondSummary = `${holdings.selectedPath}："Fixture box" ("OTHER-BOX")`
    await expect(page.getByText(firstSummary, { exact: true })).toBeVisible()
    await expect(page.getByText(secondSummary, { exact: true })).toBeVisible()
    await expect(page.getByText('"Fixture room" ("SCAN-ROOM")', { exact: true })).toHaveCount(0)
    await expect(page.getByText('"Other room" ("OTHER-ROOM")', { exact: true })).toHaveCount(0)
    await page.getByText(firstSummary, { exact: true }).click()
    await expect(page.getByText('"Fixture room" ("SCAN-ROOM")', { exact: true })).toBeVisible()
    await expect(page.getByText('"Other room" ("OTHER-ROOM")', { exact: true })).toHaveCount(0)
    await page.getByText(secondSummary, { exact: true }).click()
    await expect(page.getByText('"Other room" ("OTHER-ROOM")', { exact: true })).toBeVisible()
    await page.locator('html').evaluate((element) => { element.style.fontSize = '200%' })
    await noOverflow(page)
    expect((await new AxeBuilder({ page }).withTags(['wcag2a', 'wcag2aa', 'wcag21aa', 'wcag22aa']).analyze()).violations).toEqual([])
    const writes = watchDomainWrites(page, ['/api/v1/items', '/api/v1/units', '/api/v1/stock', '/api/v1/locations'])

    if (quantity) {
      const firstRow = page.locator('li').filter({ has: page.getByText(firstSummary, { exact: true }) })
      await firstRow.getByRole('link', { name: holdings.actions.transfer, exact: true }).click()
      await page.getByRole('combobox', { name: holdings.fields.target_location_id, exact: true }).selectOption(secondBox.id)
      await page.getByLabel(new RegExp(`^${holdings.fields.quantity_base}`)).fill('500')
      await page.getByRole('button', { name: holdings.review, exact: true }).click()
      await expect(page.getByRole('alertdialog')).toContainText('OTHER-BOX')
      await page.getByRole('alertdialog').getByRole('button', { name: holdings.confirms.transfer, exact: true }).click()
      await expect(page.getByText(holdings.done, { exact: true })).toBeVisible()
      const result = await page.request.get(`/api/v1/inventory?item_id=${item.id}`)
      expect(result.status()).toBe(200)
      const balances: components['schemas']['StockList'] = await result.json()
      expect(balances.data.find((row) => row.location_id === child.id)?.quantity_base).toBe(1000)
      expect(balances.data.find((row) => row.location_id === secondBox.id)?.quantity_base).toBe(700)
      expect(writes.map((write) => [write.method, write.path])).toEqual([['POST', '/api/v1/stock/transfer']])
    } else {
      expect(firstUnit).toBeDefined()
      await page.getByRole('link', { name: JSON.stringify(firstUnit!.asset_code), exact: true }).click()
      await page.getByRole('link', { name: holdings.moveUnit, exact: true }).click()
      await page.getByRole('combobox', { name: holdings.fields.target_location_id, exact: true }).selectOption(secondBox.id)
      await page.getByRole('button', { name: holdings.review, exact: true }).click()
      await expect(page.getByRole('alertdialog')).toContainText('OTHER-BOX')
      await page.getByRole('alertdialog').getByRole('button', { name: holdings.confirmMove, exact: true }).click()
      await expect(page.getByText(holdings.done, { exact: true })).toBeVisible()
      const actual = await page.request.get(`/api/v1/units/${firstUnit!.id}`)
      expect(actual.status()).toBe(200)
      expect((await actual.json()).location_id).toBe(secondBox.id)
      expect(writes.map((write) => [write.method, write.path])).toEqual([['POST', `/api/v1/units/${firstUnit!.id}/move`]])
      await page.getByRole('link', { name: holdings.back, exact: true }).click()
    }
    await page.reload()
    if (quantity) {
      await expect(page.getByText('1,000 "g"', { exact: true })).toBeVisible()
      await expect(page.getByText('700 "g"', { exact: true })).toBeVisible()
    } else {
      await expect(page.getByText(secondSummary, { exact: true })).toHaveCount(2)
      await expect(page.getByText(firstSummary, { exact: true })).toHaveCount(0)
    }
  })
}

for (const transport of ['storage', 'broadcast'] as const) {
  test(`clears expanded private holding locations after cross-tab logout using ${transport} only`, async ({ page, context, application }) => {
    await page.addInitScript((selected) => {
      if (selected === 'storage') Object.defineProperty(window, 'BroadcastChannel', { configurable: true, value: undefined })
      else window.addEventListener = new Proxy(window.addEventListener, { apply(target, receiver, args: unknown[]) {
        return args[0] === 'storage' ? undefined : Reflect.apply(target, receiver, args)
      } })
    }, transport)
    await provision(page, application)
    const { item } = await createFixture(page, application.url, false)
    await search(page)
    await page.getByRole('link', { name: `${holdings.nav}：${JSON.stringify(item.name)} ${JSON.stringify(item.id)}` }).click()
    await page.getByText(`${holdings.selectedPath}："Fixture box" ("SCAN-BOX")`, { exact: true }).click()
    await expect(page.getByText('"Fixture room" ("SCAN-ROOM")', { exact: true })).toBeVisible()
    const other = await context.newPage()
    try {
      await other.goto('/settings/account')
      await other.getByRole('button', { name: messages.auth.logout, exact: true }).click()
      await other.getByRole('alertdialog').getByRole('button', { name: messages.auth.logout, exact: true }).click()
      await expect(page.getByText(messages.owned.sessionClearedHelp)).toBeVisible()
      await expect(page.locator('body')).not.toContainText('Fixture room')
      await expect(page.locator('body')).not.toContainText('Fixture box')
      await expect(page.locator('body')).not.toContainText(item.name)
      await page.getByRole('link', { name: messages.scan.signIn }).click()
      await expect(page).toHaveURL(/\/login$/)
      expect((await page.evaluate(() => history.state)).usr.returnTo).toBe(`/items/${item.id}/holdings`)
    } finally { await other.close() }
  })
}

test('clears an unsent Unit move review after logout without submitting it', async ({ page, context, application }) => {
  await provision(page, application)
  const { item } = await createFixture(page, application.url, false)
  const unitReply = await page.request.get(`/api/v1/items/${item.id}/units`)
  expect(unitReply.status()).toBe(200)
  const unit: components['schemas']['Unit'] = (await unitReply.json()).data[0]
  const targetReply = await page.request.post('/api/v1/locations', { headers: await writeContext(page, application.url), data: { name: 'Private destination', code: 'PRIVATE-DST' } })
  expect(targetReply.status()).toBe(200)
  const target: Location = await targetReply.json()
  const writes = watchDomainWrites(page, ['/api/v1/units'])
  await page.goto(`/units/${unit.id}/move`)
  await page.getByRole('combobox', { name: holdings.fields.target_location_id, exact: true }).selectOption(target.id)
  await page.getByRole('button', { name: holdings.review, exact: true }).click()
  await expect(page.getByRole('alertdialog')).toContainText('PRIVATE-DST')
  const other = await context.newPage()
  try {
    await other.goto('/settings/account')
    await other.getByRole('button', { name: messages.auth.logout, exact: true }).click()
    await other.getByRole('alertdialog').getByRole('button', { name: messages.auth.logout, exact: true }).click()
    await expect(page.getByText(messages.owned.sessionClearedHelp)).toBeVisible()
    await expect(page.getByText(messages.owned.sessionClearedUncertain)).toBeVisible()
    await expect(page.getByRole('alertdialog')).toHaveCount(0)
    await expect(page.locator('body')).not.toContainText('PRIVATE-DST')
    expect(writes).toEqual([])
  } finally { await other.close() }
})

test('withholds a committed Unit move reply after logout without replaying the write', async ({ page, context, application }) => {
  const password = await provision(page, application)
  const { item } = await createFixture(page, application.url, false)
  const unitReply = await page.request.get(`/api/v1/items/${item.id}/units`)
  expect(unitReply.status()).toBe(200)
  const unit: components['schemas']['Unit'] = (await unitReply.json()).data[0]
  const targetReply = await page.request.post('/api/v1/locations', { headers: await writeContext(page, application.url), data: { name: 'Late private destination', code: 'LATE-DST' } })
  expect(targetReply.status()).toBe(200)
  const target: Location = await targetReply.json()
  const writes = watchDomainWrites(page, ['/api/v1/units'])
  let release!: () => void, committed!: () => void, delivered!: () => void
  const held = new Promise<void>((resolve) => { release = resolve })
  const received = new Promise<void>((resolve) => { committed = resolve })
  const finished = new Promise<void>((resolve) => { delivered = resolve })
  await page.route((url) => url.pathname === `/api/v1/units/${unit.id}/move`, async (route) => {
    if (route.request().method() !== 'POST') return route.continue()
    const response = await route.fetch()
    expect(response.status()).toBe(200)
    committed()
    await held
    try { await route.fulfill({ response }) } catch { /* The page may have aborted its local request. */ }
    finally { delivered() }
  })
  await page.goto(`/units/${unit.id}/move`)
  await page.getByRole('combobox', { name: holdings.fields.target_location_id, exact: true }).selectOption(target.id)
  await page.getByRole('button', { name: holdings.review, exact: true }).click()
  await page.getByRole('alertdialog').getByRole('button', { name: holdings.confirmMove, exact: true }).click()
  await received
  const other = await context.newPage()
  try {
    await other.goto('/settings/account')
    await other.getByRole('button', { name: messages.auth.logout, exact: true }).click()
    await other.getByRole('alertdialog').getByRole('button', { name: messages.auth.logout, exact: true }).click()
    await expect(page.getByText(messages.owned.sessionClearedUncertain)).toBeVisible()
    await expect(page.getByRole('alertdialog')).toHaveCount(0)
    await expect(page.locator('body')).not.toContainText('LATE-DST')
    release()
    await finished
    expect(writes.map((write) => [write.method, write.path])).toEqual([['POST', `/api/v1/units/${unit.id}/move`]])
    expect((await page.request.post('/api/v1/auth/login', { headers: { Origin: application.url }, data: { username: 'owner', password } })).status()).toBe(200)
    const current = await page.request.get(`/api/v1/units/${unit.id}`)
    expect(current.status()).toBe(200)
    expect((await current.json()).location_id).toBe(target.id)
    expect(writes).toHaveLength(1)
  } finally { release(); await other.close() }
})
