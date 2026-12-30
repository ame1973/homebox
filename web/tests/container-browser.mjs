// Invoked only by the disposable Compose smoke test. No saved browser state,
// request interception, traces, screenshots or credentials in command arguments.
import assert from 'node:assert/strict'
import { createHash, X509Certificate } from 'node:crypto'
import { readFileSync } from 'node:fs'
import { chromium, expect } from '@playwright/test'
import { BinaryBitmap, HybridBinarizer, QRCodeReader, RGBLuminanceSource } from '@zxing/library'
import { unitLookup } from '../src/features/scan/unit-lookup-messages.ts'
import { messages } from '../src/lib/messages.ts'
import { runInBootstrapWindow } from './e2e/bootstrap-clock.ts'

const { auth, holdings } = messages
let stage = 'inputs'

async function signIn(page, password) {
  await page.getByLabel(new RegExp(`^${auth.username}`)).fill('fixture-owner')
  await page.getByLabel(new RegExp(`^${auth.password}`)).fill(password)
  await page.getByRole('button', { name: auth.login, exact: true }).click()
}

async function openPublicHome(page, origin, destination) {
  stage = 'public home page'
  const requests = []
  const record = request => {
    const url = new URL(request.url())
    if (url.pathname.startsWith('/api/')) requests.push([request.method(), request.url()])
  }
  page.on('request', record)
  const health = page.waitForResponse(`${origin}/api/v1/health/live`)
  await page.goto('/')
  await expect(page).toHaveURL(`${origin}/`)
  const response = await health
  assert.equal(response.status(), 200)
  assert.equal(response.headers()['cache-control'], 'no-store')
  await expect(page.getByText(messages.connection.ok, { exact: true })).toBeVisible()
  assert(await page.evaluate(() => window.isSecureContext && document.documentElement.scrollWidth <= innerWidth))
  const setup = page.getByRole('link', { name: auth.firstTime, exact: true })
  const login = page.getByRole('link', { name: auth.login, exact: true })
  await expect(setup).toHaveAttribute('href', '/setup')
  await expect(login).toHaveAttribute('href', '/login')
  assert(!(await page.context().cookies()).some(cookie => cookie.name === 'homebox_session'))
  page.off('request', record)
  assert.deepEqual(requests, [['GET', `${origin}/api/v1/health/live`]])
  await (destination === '/setup' ? setup : login).click()
  await expect(page).toHaveURL(origin + destination)
}

async function setupAdmin(page, origin, { token, expires }) {
  const posts = []
  page.on('request', request => {
    if (request.method() === 'POST') posts.push(request.url())
  })
  const input = label => page.getByLabel(new RegExp(`^${label}`))
  const session = async () => (await page.context().cookies()).filter(cookie => cookie.name === 'homebox_session')
  await openPublicHome(page, origin, '/setup')
  stage = 'administrator setup'
  assert(await page.evaluate(() => window.isSecureContext))
  await input(auth.bootstrap).fill(token)
  await input(auth.username).fill('fixture-owner')
  await input(auth.password).fill('fixture-initial-password')
  await input(auth.confirmation).fill('fixture-initial-password')
  await runInBootstrapWindow(expires, () => page.getByRole('button', { name: auth.setup, exact: true }).click())
  await expect(page.getByText(auth.setupDone, { exact: true })).toBeVisible()
  assert.equal((await session()).length, 0)

  stage = 'mandatory password change'
  await signIn(page, 'fixture-initial-password')
  await expect(page.getByText(auth.mandatory, { exact: true })).toBeVisible()
  stage = 'initial cookie policy'
  const cookies = await session()
  assert.equal(cookies.length, 1)
  assert(cookies[0].secure && cookies[0].httpOnly && cookies[0].sameSite === 'Strict')
  stage = 'restricted inventory'
  // Keep these reads in Chromium under the same fixture certificate exception.
  const blocked = await page.evaluate(async () => {
    const response = await fetch('/api/v1/items', { cache: 'no-store' })
    return { status: response.status, code: (await response.json()).error?.code }
  })
  assert.deepEqual(blocked, { status: 403, code: 'PASSWORD_CHANGE_REQUIRED' })

  stage = 'password rotation'
  await input(auth.oldPassword).fill('fixture-initial-password')
  await input(auth.newPassword).fill('fixture-new-password')
  await input(auth.confirmation).fill('fixture-new-password')
  await page.getByRole('button', { name: auth.changePassword, exact: true }).click()
  await expect(page.getByText(auth.passwordDone, { exact: true })).toBeVisible()
  assert.equal((await session()).length, 0)
  stage = 'signed out inventory'
  assert.equal(await page.evaluate(async () => (await fetch('/api/v1/items', { cache: 'no-store' })).status), 401)
  assert.deepEqual(posts, ['setup', 'login', 'password'].map(path => `${origin}/api/v1/auth/${path}`))
}

async function createLocations(page, origin) {
  const text = messages.locations
  const input = label => page.getByLabel(new RegExp(`^${label}`))
  const writes = []
  const endpoint = `${origin}/api/v1/locations`
  page.on('request', request => {
    if (request.method() !== 'GET' && request.url().startsWith(endpoint)) writes.push(request)
  })
  stage = 'fresh login after rotation'
  await signIn(page, 'fixture-new-password')
  await expect(page.getByRole('button', { name: auth.logout, exact: true })).toBeEnabled()
  await page.getByRole('link', { name: text.nav, exact: true }).click()
  await expect(page.getByRole('heading', { name: text.empty, exact: true })).toBeVisible()

  async function create(name, code, kind, parent) {
    stage = parent ? 'child location review' : 'root location review'
    await page.getByRole('link', { name: parent ? text.createChild : text.create, exact: true }).click()
    await expect(input(text.parent)).toHaveValue(parent?.id ?? '')
    await input(text.name).fill(name)
    await input(text.code).fill(code)
    await input(text.kind).selectOption(kind)
    const review = page.getByRole('button', { name: text.review, exact: true })
    const dialog = page.getByRole('alertdialog')
    await review.click()
    await expect(dialog).toContainText(name)
    await expect(dialog).toContainText(code)
    await expect(dialog).toContainText(parent ? `${parent.name} (${parent.code})` : text.root)
    if (parent) {
      await expect(dialog).toContainText(`${text.parentProof}${parent.revision}`)
      await dialog.getByRole('button', { name: messages.mutations.cancel, exact: true }).click()
      await expect(dialog).toHaveCount(0)
      await expect(input(text.parent)).toHaveValue(parent.id)
      await review.click()
      await expect(dialog).toContainText(`${text.parentProof}${parent.revision}`)
    }
    const index = parent ? 1 : 0
    assert.equal(writes.length, index)
    stage = parent ? 'child location confirmation' : 'root location confirmation'
    const response = page.waitForResponse(endpoint)
    await dialog.getByRole('button', { name: text.confirmCreate, exact: true }).click()
    const reply = await response
    assert.equal(reply.status(), 200)
    const saved = await reply.json()
    await expect(page.getByText(text.done, { exact: true })).toBeVisible()
    await expect(page.getByRole('heading', { level: 1, name, exact: true })).toBeVisible()
    await expect(page).toHaveURL(`${origin}/locations/${saved.id}`)
    assert.equal(writes.length, index + 1)
    const write = writes[index]
    assert.equal(write.method(), 'POST')
    assert.equal(write.url(), endpoint)
    assert.equal(write.headers()['if-match'], parent ? JSON.stringify(String(parent.revision)) : undefined)
    assert(write.headers()['idempotency-key'])
    const body = { name, code, kind, parent_id: parent?.id ?? null, description: '', sort_order: 0 }
    assert.deepEqual(write.postDataJSON(), body)
    for (const [key, value] of Object.entries(body)) assert.equal(saved[key], value)
    assert.equal(saved.revision, 1)
    return saved
  }

  const room = await create('Fixture room', 'ROOM', 'room')
  const box = await create('Fixture box', 'BOX', 'box', room)
  assert.notEqual(writes[0].headers()['idempotency-key'], writes[1].headers()['idempotency-key'])
  return box
}

async function createFixtureItem(page, origin, metadata) {
  const quantity = metadata.tracking_mode === 'quantity'
  const catalog = messages.catalog
  const field = label => page.getByLabel(new RegExp(`^${label}`))
  const link = name => page.getByRole('link', { name, exact: true })
  const button = name => page.getByRole('button', { name, exact: true })
  const dialog = page.getByRole('alertdialog')
  const creates = `${origin}/api/v1/items`
  const writes = []
  page.on('request', request => {
    const url = new URL(request.url())
    if (url.origin === origin && /^\/api\/v1\/(items|units|stock)(\/|$)/.test(url.pathname) && request.method() !== 'GET') writes.push(request)
  })
  stage = 'item review'
  await expect(link(catalog.create)).toHaveAttribute('href', '/items/new')
  await link(catalog.create).click()
  await expect(page).toHaveURL(`${origin}/items/new`)
  await field(catalog.fields.name).fill(metadata.name)
  if (quantity) {
    await field(catalog.fields.tracking_mode).selectOption(metadata.tracking_mode)
    for (const key of ['unit_code', 'base_unit', 'scale_factor']) await field(catalog.fields[key]).fill(String(metadata[key]))
  }
  await button(catalog.review).click()
  const proposed = [metadata.name, quantity ? catalog.quantity : catalog.individual, metadata.unit_code, metadata.base_unit, metadata.scale_factor]
  for (const value of new Set(proposed)) {
    const fields = dialog.getByText(`${catalog.proposed}：${value}`, { exact: true })
    await expect(fields).toHaveCount(proposed.filter(entry => entry === value).length)
    await expect(fields.first()).toBeVisible()
  }
  assert.equal(writes.length, 0)
  stage = 'item confirmation'
  const created = page.waitForResponse(response => response.url() === creates && response.request().method() === 'POST')
  await dialog.getByRole('button', { name: catalog.confirmCreate, exact: true }).click()
  const reply = await created
  assert.equal(reply.status(), 200)
  const item = await reply.json()
  const placement = link(quantity ? holdings.actions.receive : holdings.createUnit)
  await expect(placement).toHaveAttribute('href', `/items/${item.id}/${quantity ? 'stock/receive' : 'units/new'}`)
  assert.equal(writes.length, 1)
  const [create] = writes
  assert.equal(create.headers()['if-match'], undefined)
  assert(create.headers()['idempotency-key'])
  assert.equal(item.revision, 1)
  const body = create.postDataJSON()
  for (const [key, value] of Object.entries(metadata)) {
    assert.equal(body[key], value)
    assert.equal(item[key], value)
  }

  return { item, create, writes, placement }
}

async function receiveFirstStock(page, origin, box) {
  const { item, create, writes, placement } = await createFixtureItem(page, origin, {
    name: 'Fixture item', tracking_mode: 'quantity', unit_code: 'kg', base_unit: 'g', scale_factor: 1000,
  })
  const receipts = `${origin}/api/v1/stock/receive`
  const dialog = page.getByRole('alertdialog')
  stage = 'initial receipt review'
  await placement.click()
  const destination = page.getByRole('combobox', { name: holdings.fields.target_location_id, exact: true })
  await expect(destination).toHaveValue('')
  await destination.selectOption(box.id)
  await page.getByLabel(new RegExp(`^${holdings.fields.quantity_base}`)).fill('1500')
  await page.getByRole('button', { name: holdings.review, exact: true }).click()
  await expect(dialog).toContainText(item.id)
  await expect(dialog).toContainText(`${holdings.ownerProof}${item.revision}`)
  await expect(dialog).toContainText(`"${box.name}" ("${box.code}")`)
  await expect(dialog).toContainText('1,500 "g"')
  const key = await dialog.getByText(holdings.requestKey).innerText()
  assert.equal(writes.length, 1)
  stage = 'initial receipt confirmation'
  await dialog.getByRole('button', { name: holdings.confirms.receive, exact: true }).click()
  await expect(page.getByText(holdings.done, { exact: true })).toBeVisible()
  await expect(page).toHaveURL(`${origin}/items/${item.id}/holdings`)
  const row = page.locator('li').filter({ has: page.getByRole('heading', { name: JSON.stringify(box.name), exact: true }) })
  await expect(row.getByText('1,500 "g"', { exact: true })).toBeVisible()
  assert.equal(writes.length, 2)
  const receipt = writes[1]
  assert.equal(receipt.url(), receipts)
  assert.equal(receipt.method(), 'POST')
  assert.equal(receipt.headers()['if-match'], JSON.stringify(String(item.revision)))
  assert.equal(key, `${holdings.requestKey}：${receipt.headers()['idempotency-key']}`)
  assert.notEqual(receipt.headers()['idempotency-key'], create.headers()['idempotency-key'])
  assert.deepEqual(receipt.postDataJSON(), { item_id: item.id, target_location_id: box.id, quantity_base: 1500, note: '' })
}

async function placeUnit(page, origin, box, serial) {
  const { item, create, writes, placement } = await createFixtureItem(page, origin, {
    name: 'Fixture camera', tracking_mode: 'individual', unit_code: 'pcs', base_unit: 'pcs', scale_factor: 1,
  })
  stage = 'unit placement review'
  await placement.click()
  const location = page.getByRole('combobox', { name: holdings.fields.location_id, exact: true })
  await expect(location).toHaveValue('')
  await location.selectOption(box)
  await page.getByRole('checkbox', { name: holdings.providedSerial, exact: true }).check()
  await page.getByLabel(new RegExp(`^${holdings.fields.serial_number}`)).fill(serial)
  await page.getByRole('button', { name: holdings.review, exact: true }).click()
  const dialog = page.getByRole('alertdialog')
  await expect(dialog).toContainText(item.id)
  await expect(dialog).toContainText(`${holdings.ownerProof}${item.revision}`)
  await expect(dialog).toContainText('"Fixture box" ("BOX")')
  await expect(dialog).toContainText(JSON.stringify(serial))
  const key = await dialog.getByText(holdings.requestKey).innerText()
  assert.equal(writes.length, 1)
  stage = 'unit placement confirmation'
  const endpoint = `${origin}/api/v1/items/${item.id}/units`
  const response = page.waitForResponse(reply => reply.url() === endpoint && reply.request().method() === 'POST')
  await dialog.getByRole('button', { name: holdings.confirmCreate, exact: true }).click()
  const reply = await response
  assert.equal(reply.status(), 200)
  const unit = await reply.json()
  await expect(page.getByText(holdings.done, { exact: true })).toBeVisible()
  await expect(page).toHaveURL(`${origin}/units/${unit.id}`)
  await expect(page.getByText('"Fixture box"', { exact: true })).toBeVisible()
  assert.equal(writes.length, 2)
  const write = writes[1]
  assert.equal(write, reply.request())
  assert.equal(write.headers()['if-match'], JSON.stringify(String(item.revision)))
  assert(write.headers()['idempotency-key'])
  assert.equal(key, `${holdings.requestKey}：${write.headers()['idempotency-key']}`)
  assert.notEqual(write.headers()['idempotency-key'], create.headers()['idempotency-key'])
  const body = { location_id: box, serial_number: serial, status: 'stored', notes: '' }
  assert.deepEqual(write.postDataJSON(), body)
  assert.equal(unit.item_id, item.id)
  assert.equal(unit.revision, 1)
  for (const [field, value] of Object.entries(body)) assert.equal(unit[field], value)
}

async function findUnit(page, origin, unit) {
  stage = 'unit serial lookup'
  const endpoint = `${origin}/api/v1/search/unit-identifiers`
  const posts = []
  page.on('request', request => { if (request.method() !== 'GET') posts.push(request) })
  await page.getByRole('button', { name: unitLookup.open, exact: true }).click()
  await page.getByLabel(unitLookup.input).fill(unit.serial_number)
  const response = page.waitForResponse(endpoint)
  await page.getByRole('button', { name: unitLookup.search, exact: true }).click()
  const reply = await response
  assert.equal(reply.status(), 200)
  assert.deepEqual(reply.request().postDataJSON(), { value: unit.serial_number, limit: 20 })
  const results = page.getByRole('region', { name: unitLookup.results })
  await expect(results.getByRole('listitem')).toHaveCount(1)
  await expect(results).toContainText(unitLookup.serial)
  await expect(results).toContainText(unit.item_id)
  await expect(results).toContainText(unit.location_id)
  await expect(page).toHaveURL(`${origin}/scan`)
  stage = 'unit detail after restart'
  const open = results.getByRole('link', { name: `${messages.scan.nativeOpenUnit}：${JSON.stringify(unit.id)}`, exact: true })
  await open.click()
  await expect(page).toHaveURL(`${origin}/units/${unit.id}`)
  assert(!JSON.stringify(await page.evaluate(() => history.state)).includes(unit.serial_number))
  for (const value of [unit.asset_code, unit.serial_number, 'Fixture box']) {
    await expect(page.getByText(JSON.stringify(value), { exact: true })).toBeVisible()
  }
  assert.equal(posts.length, 1)
  assert.equal(posts[0], reply.request())
}

async function findSharedStock(page, origin, item, shared, inventoryReads) {
  stage = 'shared barcode lookup'
  const { value, camera, stockBarcode, cameraBarcode } = shared
  const { scan } = messages
  await page.getByRole('combobox', { name: scan.symbology }).selectOption('UPC_A')
  await page.getByRole('textbox', { name: scan.input }).fill(value)
  const response = page.waitForResponse(reply => new URL(reply.url()).pathname === '/api/v1/search/barcodes')
  await page.getByRole('button', { name: scan.search, exact: true }).click()
  const reply = await response
  const url = new URL(reply.url())
  assert.equal(url.origin, origin)
  assert.equal(reply.request().method(), 'GET')
  assert.equal(url.searchParams.get('value'), value)
  assert.equal(url.searchParams.get('symbology'), 'UPC_A')
  assert.equal(reply.status(), 200)
  assert.equal(reply.headers()['cache-control'], 'no-store')
  const result = await reply.json()
  assert.equal(result.next_cursor, null)
  assert.equal(result.matches.length, 2)
  const list = page.getByRole('list', { name: scan.results, exact: true })
  await expect(list.getByRole('listitem')).toHaveCount(2)
  for (const [id, barcode, name] of [[item, stockBarcode, 'Fixture item'], [camera, cameraBarcode, 'Fixture camera']]) {
    assert.deepEqual(result.matches.find(match => match.item_id === id), {
      item_id: id, barcode_id: barcode, symbology: 'UPC_A', normalized_value: value,
    })
    const row = list.getByRole('listitem').filter({ has: page.getByRole('heading', { name: JSON.stringify(name), exact: true }) })
    await expect(row).toContainText(JSON.stringify(barcode))
    await expect(row.getByRole('link', { name: `${holdings.nav}：${JSON.stringify(name)} ${JSON.stringify(id)}`, exact: true }))
      .toHaveAttribute('href', `/items/${id}/holdings`)
  }
  stage = 'select stock by barcode'
  await expect(page).toHaveURL(`${origin}/scan`)
  assert.deepEqual(inventoryReads, [])
  await list.locator(`a[href="/items/${item}/holdings"]`).click()
  await expect(page).toHaveURL(`${origin}/items/${item}/holdings`)
  assert(!JSON.stringify(await page.evaluate(() => history.state)).includes(value))
}

async function findStock(page, origin, item, revision, inventoryReads) {
  const text = messages.catalog
  const field = page.getByRole('searchbox', { name: text.search, exact: true })
  const link = page.getByRole('link', { name: `${holdings.stock}：${JSON.stringify(item)}`, exact: true })
  async function search(term) {
    await field.fill(term)
    const response = page.waitForResponse(reply => {
      const url = new URL(reply.url())
      return url.origin === origin && url.pathname === '/api/v1/items' && reply.request().method() === 'GET' &&
        url.searchParams.get('q') === term
    })
    await page.getByRole('button', { name: text.apply, exact: true }).click()
    const reply = await response
    assert.equal(reply.status(), 200)
    assert.equal(reply.headers()['cache-control'], 'no-store')
    const result = await reply.json()
    assert.equal(result.next_cursor, null)
    return result.data
  }

  stage = 'empty catalog search'
  await expect(link).toBeVisible()
  assert.deepEqual(await search('Missing fixture'), [])
  await expect(page.getByRole('heading', { name: text.empty, exact: true })).toBeVisible()
  await expect(page.locator('a[href$="/holdings"]')).toHaveCount(0)

  stage = 'catalog search after restart'
  const matches = await search('XTURE IT')
  assert.equal(matches.length, 1)
  assert.equal(matches[0].id, item)
  assert.equal(matches[0].revision, revision)
  await expect(link).toHaveAccessibleDescription('Fixture item')
  await expect(link).toHaveAttribute('href', `/items/${item}/holdings`)
  assert.deepEqual(inventoryReads, [])
  stage = 'open stock from catalog'
  await link.click()
}

async function openPhotos(page, origin, item) {
  const text = messages.media
  stage = 'item photo link'
  const photos = page.getByRole('link', { name: text.nav, exact: true })
  const route = `/photos?owner_type=item&owner_id=${item}`
  await expect(photos).toHaveAttribute('href', route)
  await photos.click()
  await expect(page).toHaveURL(origin + route)
  return route
}

async function previewPhoto(page, origin, id, digest, reads, mediaID = 'photo') {
  const text = messages.media
  const content = `${origin}/api/v1/media/${mediaID}/content`
  const open = page.getByRole('button', { name: `${text.preview} ${JSON.stringify(id)}`, exact: true })
  const image = page.getByRole('img', { name: text.previewAlt, exact: true })
  await expect(open).toBeEnabled()
  await expect(image).toHaveCount(0)
  assert.deepEqual(reads, [])
  stage = 'private original'
  const response = page.waitForResponse(content)
  await open.click()
  const reply = await response
  assert.equal(reply.status(), 200)
  assert.equal(reply.headers()['cache-control'], 'no-store')
  assert.equal(createHash('sha256').update(await reply.body()).digest('hex'), digest)
  await expect(image).toBeVisible()
  await expect(image).toHaveAttribute('src', /^blob:/)
  assert.deepEqual(await image.evaluate(async img => {
    await img.decode()
    return [img.naturalWidth, img.naturalHeight]
  }), [64, 48])
  assert.deepEqual(reads, [new URL(content).pathname])
  if (mediaID !== 'photo') assert.deepEqual(await image.evaluate(img => {
    const ctx = document.createElement('canvas').getContext('2d')
    ctx.drawImage(img, 0, 0)
    return [...ctx.getImageData(32, 24, 1, 1).data]
  }), [224, 80, 32, 255])
  return { open, content }
}

async function uploadPhoto(page, origin, item, revision, reads, writes) {
  const text = messages.capture, media = messages.media
  const click = name => page.getByRole('button', { name, exact: true }).click()
  await openPhotos(page, origin, item)
  stage = 'capture input'
  await page.getByRole('link', { name: media.capture, exact: true }).click()
  const bytes = await page.evaluate(() => {
    const canvas = document.createElement('canvas')
    canvas.width = 64; canvas.height = 48
    const ctx = canvas.getContext('2d')
    ctx.fillStyle = '#e05020'; ctx.fillRect(0, 0, 64, 48)
    return canvas.toDataURL('image/png').split(',')[1]
  })
  await page.getByLabel(text.fileInput).setInputFiles({ name: 'fixture.png', mimeType: 'image/png', buffer: Buffer.from(bytes, 'base64') })
  await click(text.showOutput)
  await click(text.prepareSave)
  await expect(page.getByRole('button', { name: text.confirmUpload })).toBeEnabled()
  await click(text.returnEdit)
  await click(text.showOutput)
  await click(text.prepareSave)
  const key = await page.getByText(media.requestKey).innerText()
  assert.equal(writes.length, 0)
  stage = 'upload confirmation'
  const endpoint = `${origin}/api/v1/media`
  const upload = page.waitForResponse(reply => reply.url() === endpoint && reply.request().method() === 'POST')
  await click(text.confirmUpload)
  const response = await upload
  assert.equal(response.status(), 200)
  assert.equal(response.headers().etag, '"1"')
  assert.equal(response.headers()['cache-control'], 'no-store')
  const image = await response.json()
  assert.match(image.id, /^[a-zA-Z0-9_-]+$/)
  assert.deepEqual([image.verification, image.mime_type, image.width, image.height], ['verified', 'image/png', 64, 48])
  await expect(page.getByText(text.uploaded, { exact: true })).toBeVisible()
  assert.equal(writes.length, 1)
  assert.equal(writes[0], response.request())
  const uploadKey = writes[0].headers()['idempotency-key']
  assert(uploadKey)
  assert.equal(key, `${media.requestKey}：${uploadKey}`)
  assert.equal(writes[0].headers()['if-match'], undefined)
  stage = 'uploaded photo link'
  await click(text.reviewLink)
  await expect(page.getByRole('heading', { name: media.attachReviewTitle })).toBeVisible()
  const linkKey = await page.getByText(media.requestKey).innerText()
  assert.equal(writes.length, 1)
  const link = page.waitForResponse(reply => reply.url() === `${endpoint}/${image.id}/links` && reply.request().method() === 'POST')
  await click(media.confirmAttach)
  const saved = await link
  assert.equal(saved.status(), 200)
  assert.equal(saved.headers().etag, '"1"')
  await expect(page.getByText(text.linked, { exact: true })).toBeVisible()
  assert.equal(writes.length, 2)
  assert.equal(writes[1], saved.request())
  assert.equal(writes[1].headers()['if-match'], '"1"')
  assert.notEqual(linkKey, key)
  assert.equal(linkKey, `${media.requestKey}：${writes[1].headers()['idempotency-key']}`)
  assert.deepEqual(writes[1].postDataJSON(), { item_id: item, owner_revision: revision, is_cover: false, sort_order: 0, description: '' })
  await page.getByRole('link', { name: text.back, exact: true }).click()
  await previewPhoto(page, origin, (await saved.json()).id, image.sha256, reads, image.id)
}

async function attachPhoto(page, origin, item, revision, attach, reads, writes) {
  const text = messages.media
  const route = await openPhotos(page, origin, item)
  stage = 'unlinked photo selection'
  await expect(page.getByRole('heading', { name: text.empty, exact: true })).toBeVisible()
  await page.getByRole('link', { name: text.attach, exact: true }).click()
  await page.getByText(text.picker, { exact: true }).click()
  await page.getByRole('button', { name: `${text.pickerChoose}："photo"` }).click()
  await previewPhoto(page, origin, 'photo', attach.digest, reads)

  stage = 'attachment review'
  const review = page.getByRole('button', { name: text.reviewAttach, exact: true })
  const dialog = page.getByRole('alertdialog')
  await review.click()
  await expect(dialog).toBeVisible()
  await expect(page.locator('img')).toHaveCount(0)
  await dialog.getByRole('button', { name: messages.mutations.cancel, exact: true }).click()
  await expect(dialog).toHaveCount(0)
  await review.click()
  for (const [label, value] of [
    [text.owner, `${text.ownerKinds.item}："Fixture item"；${JSON.stringify(item)}`],
    [text.version, revision], [text.mediaID, '"photo"'], [text.mediaVersion, attach.revision],
    [text.selectedMedia, text.verified], [text.ownerLinkCount, 0], [text.membershipCount, 0],
  ]) {
    const field = dialog.locator('dl > div').filter({ has: page.getByText(label, { exact: true }) })
    await expect(field.locator('dd')).toHaveText(String(value))
  }
  const key = await dialog.getByText(text.requestKey).innerText()
  assert.equal(writes.length, 0)
  stage = 'attachment confirmation'
  const endpoint = `${origin}/api/v1/media/photo/links`
  const response = page.waitForResponse(reply => reply.url() === endpoint && reply.request().method() === 'POST')
  await dialog.getByRole('button', { name: text.confirmAttach, exact: true }).click()
  const reply = await response
  assert.equal(reply.status(), 200)
  assert.equal(reply.headers().etag, '"1"')
  const saved = await reply.json()
  assert(saved.id)
  assert.equal(saved.revision, 1)
  await expect(page).toHaveURL(origin + route)
  await expect(page.getByText(text.done, { exact: true })).toBeVisible()
  await expect(page.getByRole('button', { name: `${text.preview} ${JSON.stringify(saved.id)}`, exact: true })).toBeEnabled()
  assert.deepEqual(reads, ['/api/v1/media/photo/content'])
  assert.equal(writes.length, 1)
  const [write] = writes
  assert.equal(write, reply.request())
  assert.equal(write.headers()['if-match'], JSON.stringify(String(attach.revision)))
  assert(write.headers()['idempotency-key'])
  assert.equal(key, `${text.requestKey}：${write.headers()['idempotency-key']}`)
  assert.deepEqual(write.postDataJSON(), { item_id: item, owner_revision: revision, is_cover: false, sort_order: 0, description: '' })
}

async function verifyPhoto(page, origin, item, photo, reads) {
  const text = messages.media
  await openPhotos(page, origin, item)
  const { open, content } = await previewPhoto(page, origin, photo.link, photo.digest, reads, photo.id)
  stage = 'photo logout'
  const other = await page.context().newPage()
  await other.goto('/settings/account')
  await other.getByRole('button', { name: auth.logout, exact: true }).click()
  await other.getByRole('alertdialog').getByRole('button', { name: auth.logout, exact: true }).click()
  await expect(other.getByText(auth.logoutDone)).toBeVisible()
  await expect(page.getByText(text.sessionClearedHelp)).toBeVisible()
  await expect(page.locator('img')).toHaveCount(0)
  await expect(open).toHaveCount(0)
  assert.deepEqual(reads, [new URL(content).pathname])
  assert.equal(await page.evaluate(async url => (await fetch(url, { cache: 'no-store' })).status, content), 401)
}

async function consumeFromRoom(page, origin, item, room, revision, row, writes) {
  stage = 'reject room overdraw'
  const link = row('Fixture room').getByRole('link', { name: holdings.actions.consume, exact: true })
  await expect(link).toHaveAttribute('href', `/items/${item}/stock/consume?location=${room}`)
  await link.click()
  await expect(page.getByRole('combobox', { name: holdings.fields.source_location_id, exact: true })).toHaveValue(room)
  const amount = page.getByLabel(new RegExp(`^${holdings.fields.quantity_base}`))
  const review = page.getByRole('button', { name: holdings.review, exact: true })
  const dialog = page.getByRole('alertdialog')
  await amount.fill('501')
  await review.click()
  await expect(page.getByText(holdings.insufficient, { exact: true })).toBeVisible()
  await expect(dialog).toHaveCount(0)
  assert.equal(writes.length, 0)

  stage = 'consume review'
  await amount.fill('125')
  await review.click()
  await expect(dialog).toContainText(item)
  await expect(dialog).toContainText(`${holdings.ownerProof}${revision}`)
  await expect(dialog).toContainText('ROOM')
  await expect(dialog).toContainText('500 "g"')
  await expect(dialog).toContainText('375 "g"')
  const key = await dialog.getByText(holdings.requestKey).innerText()
  assert.equal(writes.length, 0)
  stage = 'consume confirmation'
  await dialog.getByRole('button', { name: holdings.confirms.consume, exact: true }).click()
  await expect(page.getByText(holdings.done, { exact: true })).toBeVisible()
  await expect(row('Fixture room').getByText('375 "g"', { exact: true })).toBeVisible()
  await expect(row('Fixture box').getByText('1,000 "g"', { exact: true })).toBeVisible()
  assert.equal(writes.length, 1)
  const [request] = writes
  assert.equal(request.method(), 'POST')
  assert.equal(request.url(), `${origin}/api/v1/stock/consume`)
  assert.equal(request.headers()['if-match'], JSON.stringify(String(revision)))
  assert.equal(key, `${holdings.requestKey}：${request.headers()['idempotency-key']}`)
  assert.deepEqual(request.postDataJSON(), { item_id: item, source_location_id: room, quantity_base: 125, note: '' })
}

async function makeRoomLabel(page, origin, room) {
  stage = 'generate room label'
  await page.goto(`/locations/${room}`)
  await expect(page.getByRole('heading', { level: 1, name: 'Fixture room', exact: true })).toBeVisible()
  const create = page.getByRole('button', { name: messages.qr.create, exact: true })
  await expect(create).toHaveAttribute('aria-disabled', 'false')
  await create.click()
  const svg = page.getByRole('img', { name: messages.qr.locationImage })
  await expect(svg).toBeVisible()
  stage = 'decode room label'
  // Decode the rendered modules, not the address printed beside the image.
  const { width, pixels } = await svg.evaluate(async element => {
    const label = element.cloneNode(true)
    const modules = Number(label.getAttribute('viewBox')?.split(/\s+/)[2])
    if (!Number.isInteger(modules) || modules < 29 || modules > 185) throw new Error('Invalid label size')
    const width = modules * 4
    label.setAttribute('width', String(width)); label.setAttribute('height', String(width))
    const url = URL.createObjectURL(new Blob([new XMLSerializer().serializeToString(label)], { type: 'image/svg+xml' }))
    try {
      const image = new Image(); image.src = url; await image.decode()
      const canvas = document.createElement('canvas'); canvas.width = canvas.height = width
      const ctx = canvas.getContext('2d')
      ctx.drawImage(image, 0, 0)
      const rgba = ctx.getImageData(0, 0, width, width).data
      return { width, pixels: Array.from({ length: width * width }, (_, i) => rgba[i * 4]) }
    } finally { URL.revokeObjectURL(url) }
  })
  const source = new RGBLuminanceSource(new Uint8ClampedArray(pixels), width, width)
  const decoded = new QRCodeReader().decode(new BinaryBitmap(new HybridBinarizer(source))).getText()
  assert.equal(decoded, `${origin}/l/${room}`)
  await expect(page.getByText(decoded, { exact: true })).toBeVisible()
  return decoded
}

async function openRoomLabel(page, origin, room, box, item, label) {
  stage = 'manual room label'
  assert.equal(label, `${origin}/l/${room}`)
  const { scan, locations } = messages
  await page.getByRole('link', { name: scan.nav, exact: true }).click()
  await expect(page).toHaveURL(`${origin}/scan`)
  const path = `/locations/${room}`, reads = []
  page.on('request', request => {
    const url = new URL(request.url())
    if (url.pathname === '/api/v1/search/barcodes' || url.pathname.startsWith(`/api/v1${path}`)) reads.push(url.pathname)
  })
  await page.getByRole('combobox', { name: scan.symbology }).selectOption('QR_CODE')
  const input = page.getByRole('textbox', { name: scan.input })
  await input.fill('https://outside.example/l/fixture')
  await expect(page.getByText(scan.nativeUntrustedQR, { exact: true })).toBeVisible()
  await expect(page.locator('form a')).toHaveCount(0)
  await input.fill(label)
  const open = page.getByRole('link', { name: scan.nativeOpenLocation, exact: true })
  await expect(open).toHaveAttribute('href', path)
  await expect(page).toHaveURL(`${origin}/scan`)
  assert.deepEqual(reads, [])
  await open.click()
  stage = 'open room detail'
  await expect(page).toHaveURL(origin + path)
  await expect(page.getByRole('heading', { level: 1, name: 'Fixture room', exact: true })).toBeVisible()
  const panel = page.getByRole('region', { name: locations.contentsTitle, exact: true })
  for (const scope of ['subtree', 'direct']) {
    stage = `${scope} room contents`
    const control = scope === 'subtree' ? panel.getByRole('button', { name: locations.contentsOpen })
      : panel.getByRole('radio', { name: locations.contentsDirect, exact: true })
    await expect(control).toHaveAttribute('aria-disabled', 'false')
    const pending = page.waitForResponse(reply => new URL(reply.url()).pathname === `/api/v1${path}/contents`)
    await control.click()
    const reply = await pending
    assert.equal(reply.status(), 200)
    assert.equal(reply.headers()['cache-control'], 'no-store')
    assert.equal(new URL(reply.url()).searchParams.get('scope'), scope)
    const current = await reply.json()
    assert.equal(current.location_id, room)
    assert.equal(current.scope, scope)
    assert.equal(current.next_cursor, null)
    const expected = [[item, room, 375, 'g', 2]]
    if (scope === 'subtree') expected.push([item, box, 1000, 'g', 2])
    assert.deepEqual(current.stock.map(row => [row.item_id, row.location_id, row.quantity_base, row.base_unit, row.revision]).sort(), expected.sort())
    await expect(panel.getByText('375 "g"', { exact: true })).toBeVisible()
    await expect(panel.getByText('1,000 "g"', { exact: true })).toHaveCount(scope === 'subtree' ? 1 : 0)
  }
  assert(reads.includes(`/api/v1${path}`) && !reads.includes('/api/v1/search/barcodes'))
}

async function exercise({ port, certificate, setup, item, box, room, revision, transfer, photo, attach, placeSerial, lookupUnit, shared, consume, roomLabel }) {
  assert.equal(process.versions.node, readFileSync(new URL('../../.node-version', import.meta.url), 'utf8').trim())
  assert(Number.isInteger(port) && port > 0 && port <= 65535)
  const origin = `https://127.0.0.1:${port}`
  const mobile = setup !== undefined || attach !== undefined || placeSerial !== undefined || transfer === true
  // The Python client independently verifies the certificate. Limit Chromium's
  // self-signed exception to this one ephemeral fixture public key.
  const cert = new X509Certificate(certificate)
  assert.equal(cert.checkIP('127.0.0.1'), '127.0.0.1')
  const pin = createHash('sha256').update(cert.publicKey.export({ type: 'spki', format: 'der' })).digest('base64')
  stage = 'launch'
  const browser = await chromium.launch({ args: [`--ignore-certificate-errors-spki-list=${pin}`], timeout: 15000 })
  try {
    const context = await browser.newContext({ baseURL: origin, locale: 'zh-TW',
      viewport: mobile ? { width: 390, height: 844 } : { width: 1440, height: 900 },
      isMobile: mobile, hasTouch: mobile })
    const page = await context.newPage()
    page.setDefaultTimeout(8000)
    if (setup !== undefined) {
      await setupAdmin(page, origin, setup)
      const destination = await createLocations(page, origin)
      await receiveFirstStock(page, origin, destination)
      await context.close()
      return
    }
    if (placeSerial !== undefined || lookupUnit !== undefined) {
      stage = 'unit login'
      const entry = lookupUnit ? '/scan' : '/items'
      await page.goto(entry)
      await expect(page).toHaveURL(`${origin}/login`)
      await signIn(page, 'fixture-new-password')
      await expect(page).toHaveURL(origin + entry)
      if (lookupUnit) await findUnit(page, origin, lookupUnit)
      else await placeUnit(page, origin, box, placeSerial)
      await context.close()
      return
    }
    assert.match(item, /^[a-zA-Z0-9_-]+$/)
    assert.equal(typeof transfer, 'boolean')
    const route = `/items/${item}/holdings`
    const writes = [], photoReads = [], inventoryReads = []
    page.on('request', request => {
      const url = new URL(request.url())
      if (url.origin !== origin) return
      if (url.pathname.startsWith('/api/v1/media/') && url.pathname.endsWith('/content')) photoReads.push(url.pathname)
      if (url.pathname === '/api/v1/inventory' && request.method() === 'GET') inventoryReads.push(url.searchParams.get('item_id'))
      if (/^\/api\/v1\/(items|units|inventory|stock|media|barcodes|locations)(\/|$)/.test(url.pathname) && request.method() !== 'GET') writes.push(request)
    })
    stage = 'anonymous deep link'
    const entry = shared ? '/scan' : mobile ? route : '/items'
    const fromHome = shared && consume === false
    if (fromHome) await openPublicHome(page, origin, '/login')
    else await page.goto(entry)
    await expect(page).toHaveURL(`${origin}/login`)
    await expect(page.getByText(/Fixture item/)).toHaveCount(0)
    await expect(page.locator('a[href$="/holdings"]')).toHaveCount(0)
    assert(await page.evaluate(() => window.isSecureContext))
    stage = 'login'
    await signIn(page, 'fixture-new-password')
    if (fromHome) {
      stage = 'scan from account after restart'
      await expect(page).toHaveURL(`${origin}/settings/account`)
      await expect(page.getByRole('button', { name: auth.logout, exact: true })).toBeEnabled()
      await page.getByRole('link', { name: messages.scan.nav, exact: true }).click()
    }
    await expect(page).toHaveURL(origin + entry)
    let decoded
    if (shared && consume) {
      decoded = await makeRoomLabel(page, origin, room)
      await page.getByRole('link', { name: messages.scan.nav, exact: true }).click()
      await expect(page).toHaveURL(`${origin}/scan`)
    }
    if (shared) await findSharedStock(page, origin, item, shared, inventoryReads)
    else if (!mobile) await findStock(page, origin, item, revision, inventoryReads)
    await expect(page).toHaveURL(origin + route)
    await expect(page.getByRole('heading', { name: '"Fixture item"', exact: true })).toBeVisible()
    const row = name => page.locator('li').filter({ has: page.getByRole('heading', { name: JSON.stringify(name), exact: true }) })
    const source = row('Fixture box')
    if (transfer || attach) {
      stage = 'source balance'
      await expect(source.getByText('1,500 "g"', { exact: true })).toBeVisible()
    }
    if (attach) {
      assert(!transfer && !photo)
      if (attach.upload) await uploadPhoto(page, origin, item, revision, photoReads, writes)
      else await attachPhoto(page, origin, item, revision, attach, photoReads, writes)
      await context.close()
      return
    }
    if (transfer) {
      await source.getByRole('link', { name: holdings.actions.transfer, exact: true }).click()
      await expect(page.getByRole('combobox', { name: holdings.fields.source_location_id, exact: true })).toHaveValue(box)
      await page.getByRole('combobox', { name: holdings.fields.target_location_id, exact: true }).selectOption(room)
      await page.getByLabel(new RegExp(`^${holdings.fields.quantity_base}`)).fill('500')
      stage = 'transfer review'
      await page.getByRole('button', { name: holdings.review, exact: true }).click()
      const dialog = page.getByRole('alertdialog')
      await expect(dialog).toContainText(item)
      await expect(dialog).toContainText(`${holdings.ownerProof}${revision}`)
      await expect(dialog).toContainText('1,000 "g"')
      await expect(dialog).toContainText('500 "g"')
      const key = await dialog.getByText(holdings.requestKey).innerText()
      assert.equal(writes.length, 0)
      stage = 'transfer confirmation'
      await dialog.getByRole('button', { name: holdings.confirms.transfer, exact: true }).click()
      await expect(page.getByText(holdings.done, { exact: true })).toBeVisible()
      assert.equal(writes.length, 1)
      const [request] = writes
      assert.equal(request.method(), 'POST')
      assert.equal(request.url(), `${origin}/api/v1/stock/transfer`)
      assert.equal(request.headers()['if-match'], JSON.stringify(String(revision)))
      assert.equal(key, `${holdings.requestKey}：${request.headers()['idempotency-key']}`)
      assert.deepEqual(request.postDataJSON(), { item_id: item, source_location_id: box, target_location_id: room, quantity_base: 500, note: '' })
    }
    stage = 'final balances'
    await expect(source.getByText('1,000 "g"', { exact: true })).toBeVisible()
    const roomBalance = shared && consume === false ? '375 "g"' : '500 "g"'
    await expect(row('Fixture room').getByText(roomBalance, { exact: true })).toBeVisible()
    assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth))
    if (!mobile) assert.deepEqual(inventoryReads, [item])
    if (photo) await verifyPhoto(page, origin, item, photo, photoReads)
    assert.equal(writes.length, transfer ? 1 : 0)
    if (shared) {
      assert.equal(typeof consume, 'boolean')
      if (consume) await consumeFromRoom(page, origin, item, room, revision, row, writes)
      else {
        await openRoomLabel(page, origin, room, box, item, roomLabel)
        assert.equal(writes.length, 0)
      }
    }
    await context.close()
    // Private pipe to the parent drill only, never a diagnostic.
    if (decoded) process.stdout.write(decoded)
  } finally {
    await browser.close()
  }
}

try {
  await exercise(JSON.parse(readFileSync(0, 'utf8')))
} catch {
  // Never print raw request data, form values or a Playwright call log.
  console.error(`Container browser failed at ${stage}`)
  process.exitCode = 1
}
