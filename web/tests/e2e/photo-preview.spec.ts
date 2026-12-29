import { createHash } from 'node:crypto'
import { mkdirSync, statSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { DatabaseSync } from 'node:sqlite'
import type { Page } from '@playwright/test'
import AxeBuilder from '@axe-core/playwright'
import { unitLookup } from '../../src/features/scan/unit-lookup-messages.ts'
import { messages } from '../../src/lib/messages.ts'
import { test, expect } from './auth-fixture.ts'
import { leaveDocument, permitBFCache, returnFromBFCache } from './bfcache-helpers.ts'
import { noOverflow, provision, watchDomainWrites, writeContext } from './domain-helpers.ts'

const text = messages.media
const caption = '合成雙色測試圖'
const hash = (data: string | Buffer) => createHash('sha256').update(data).digest('hex')

// Offline fixture only: one 64x48 two-color PNG without metadata. The real
// reader checks the digest, database-bound markers and image, not an HTTP mock.
function prepare(database: string) {
  const png = Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAEAAAAAwCAIAAAAuKetIAAAAS0lEQVR4nO3PMQ0AMAgAMHxMFyomY/LmAiVY4OFrUgONk3fVq78qBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBASmGmnmQw96+knMAAAAAElFTkSuQmCC', 'base64')
  const digest = hash(png), now = '2026-12-28T00:00:00Z'
  const db = new DatabaseSync(database)
  try {
    const instance = db.prepare('SELECT server_instance_id FROM sync_state WHERE singleton=1').get()?.server_instance_id
    const stat = statSync(database, { bigint: true })
    const root = `${database}.media`, objects = join(root, 'objects')
    for (const [role, dir] of [['root', root], ['objects', objects]] as const) {
      mkdirSync(dir, { mode: 0o700 })
      writeFileSync(join(dir, '.homebox-owner'), `homebox-media-v2\n${instance}\n${stat.dev}:${stat.ino}\n${hash(database)}\n${role}\n`, { flag: 'wx', mode: 0o400 })
    }
    writeFileSync(join(objects, `sha256-${digest}`), png, { flag: 'wx', mode: 0o400 })
    db.exec('PRAGMA foreign_keys=ON; BEGIN IMMEDIATE')
    db.prepare("INSERT INTO media(id,storage_key,sha256,mime_type,width,height,bytes,created_at,verification) VALUES('photo',?,?,'image/png',64,48,?,?,'verified')").run(`sha256-${digest}`, digest, png.length, now)
    db.exec("INSERT INTO projection_revisions(entity_type,entity_id,revision) VALUES('media','photo',1)")
    db.prepare("INSERT INTO current_projections(entity_type,entity_id,entity_revision,payload_json,updated_at) VALUES('media','photo',1,?,?)").run(JSON.stringify({ id: 'photo', sha256: digest, thumb_url: null, width: 64, height: 48, thumb_sha256: null, mime_type: 'image/png', bytes: png.length, perceptual_hash: null }), now)
    db.exec('COMMIT')
  } finally { db.close() }
}

test.use({ launchOptions: { channel: 'chromium', ignoreDefaultArgs: ['--disable-back-forward-cache'] }, trace: 'off', screenshot: 'off', video: 'off', applicationDatabaseFixture: { prepare, privateMedia: true } })

test('restores a redacted list without replaying the original read', async ({ page, application }) => {
  await provision(page, application)
  const item = await page.request.post('/api/v1/items', { headers: await writeContext(page, application.url), data: { name: '測試物品' } })
  expect(item.status()).toBe(200)
  const { id, revision } = await item.json()
  const link = await page.request.post('/api/v1/media/photo/links', { headers: await writeContext(page, application.url, 1), data: { item_id: id, owner_revision: revision, description: caption } })
  expect(link.status()).toBe(200)
  const diagnostics = await permitBFCache(page, application.url)
  // Never change the original response: the client requires no-store.
  let reads = 0
  await page.route('**/media/photo/content', async (route) => { reads++; await route.continue() })
  await page.goto(`/photos?owner_type=item&owner_id=${id}`)
  const open = page.getByRole('button', { name: new RegExp(`^${text.preview} `) })
  await open.click()
  await expect(page.getByRole('img', { name: caption })).toBeVisible()
  await leaveDocument(page, false)
  await returnFromBFCache(page, diagnostics)
  await expect(page.getByRole('heading', { name: text.restoreTitle })).toBeVisible()
  await expect(page.locator('body')).not.toContainText(caption)
  await expect(page.locator('img')).toHaveCount(0)
  await page.getByRole('button', { name: messages.scan.restoreContinue }).click()
  await expect(open).toBeEnabled()
  await expect(page.locator('img')).toHaveCount(0)
  expect(reads).toBe(1)
})

function fixtureWriter(page: Page, origin: string) {
  return async (path: string, data: object, proof?: number) => {
    const response = await page.request.post(`/api/v1/${path}`, { data, headers: await writeContext(page, origin, proof) })
    expect(response.status()).toBe(200)
    return await response.json() as { id: string; revision: number }
  }
}

test('releases an undecodable preview and reopens the stored photo only on request', async ({ page, application }) => {
  await provision(page, application)
  const create = fixtureWriter(page, application.url)
  const item = await create('items', { name: '測試相機' })
  const link = await create('media/photo/links', { item_id: item.id, owner_revision: item.revision, description: caption }, 1)
  const writes = watchDomainWrites(page, ['/api/v1/items', '/api/v1/media'])
  const reads = watchPhotoReads(page)
  const originals = () => reads.filter(path => path === '/api/v1/media/photo/content')
  await page.goto(`/photos?owner_type=item&owner_id=${item.id}`)
  const open = page.getByRole('button', { name: `${text.preview} ${JSON.stringify(link.id)}`, exact: true })
  await expect(open).toBeEnabled()
  // Keep the authenticated response and digest check intact. Only the first
  // local image URL receives invalid PNG bytes, triggering Chromium's decoder.
  await page.evaluate(() => {
    const create = URL.createObjectURL.bind(URL), revoke = URL.revokeObjectURL.bind(URL)
    let failedURL: string | undefined
    URL.createObjectURL = blob => {
      if (failedURL || !(blob instanceof Blob) || blob.type !== 'image/png') return create(blob)
      failedURL = create(new Blob(['invalid'], { type: blob.type }))
      return failedURL
    }
    URL.revokeObjectURL = url => {
      revoke(url)
      if (url === failedURL) document.documentElement.dataset.previewReleased = 'yes'
    }
  })
  await open.click()
  await expect(page.getByRole('alert').filter({ hasText: text.previewFailed })).toBeVisible()
  await expect(page.locator('html')).toHaveAttribute('data-preview-released', 'yes')
  await expect(page.locator('img')).toHaveCount(0)
  await expect(page.getByRole('button', { name: new RegExp(text.retryPreview) })).toHaveCount(0)
  await page.getByRole('button', { name: text.refresh, exact: true }).click()
  await expect(open).toBeEnabled()
  expect(originals()).toHaveLength(1)
  await open.click()
  const image = page.getByRole('img', { name: caption })
  expect(await image.evaluate(async (img: HTMLImageElement) => { await img.decode(); return [img.naturalWidth, img.naturalHeight] })).toEqual([64, 48])
  await expect(page.getByText(text.previewFailed)).toHaveCount(0)
  expect(originals()).toHaveLength(2)
  expect(writes).toEqual([])
})

test('retries a rate-limited or unavailable original only on request', async ({ page, application }) => {
  await provision(page, application)
  const create = fixtureWriter(page, application.url)
  const item = await create('items', { name: '測試相機' })
  const link = await create('media/photo/links', { item_id: item.id, owner_revision: item.revision, description: caption }, 1)
  const writes = watchDomainWrites(page, ['/api/v1/items', '/api/v1/media'])
  let reads = 0
  await page.route('**/media/photo/content', async route => {
    reads++
    if (reads > 2) return route.continue()
    const limited = reads === 1
    await route.fulfill({ status: limited ? 429 : 503, contentType: 'application/json',
      headers: { 'Cache-Control': 'no-store', 'Retry-After': limited ? '1' : '9999' },
      body: JSON.stringify({ error: { code: limited ? 'RATE_LIMITED' : 'SERVICE_UNAVAILABLE', message: 'private server detail' } }) })
  })
  await page.goto(`/photos?owner_type=item&owner_id=${item.id}`)
  const button = (label: string) => page.getByRole('button', { name: `${label} ${JSON.stringify(link.id)}`, exact: true })
  await button(text.preview).click()
  const alert = page.getByRole('alert').filter({ hasText: text.previewRate })
  await expect(alert).toContainText(`${messages.auth.seconds}1`)
  await expect(page.locator('img')).toHaveCount(0)
  await page.waitForTimeout(1100)
  expect(reads).toBe(1)
  await button(text.retryPreview).click()
  await expect(page.getByText(text.previewService, { exact: true })).toBeVisible()
  await expect(page.locator('body')).not.toContainText(messages.auth.seconds)
  await expect(page.locator('body')).not.toContainText('private server detail')
  await expect(page.locator('img')).toHaveCount(0)
  await noOverflow(page)
  expect(reads).toBe(2)
  await button(text.retryPreview).click()
  await expect(page.getByRole('img', { name: caption })).toBeVisible()
  await expect(button(text.retryPreview)).toHaveCount(0)
  await expect(page.getByText(text.previewService)).toHaveCount(0)
  expect(reads).toBe(3)
  expect(writes).toEqual([])
})

test('previews an unlinked original before confirming attachment and reopens it after restart', async ({ page, application }) => {
  await provision(page, application)
  const owner = await fixtureWriter(page, application.url)('items', { name: '相機' })
  const writes = watchDomainWrites(page, ['/api/v1/media', '/api/v1/items'])
  let reads = 0
  page.on('request', (request) => { if (new URL(request.url()).pathname === '/api/v1/media/photo/content') reads++ })
  const list = `/photos?owner_type=item&owner_id=${owner.id}`
  await page.goto(list)
  await page.getByRole('link', { name: text.attach, exact: true }).click()
  await page.getByText(text.picker, { exact: true }).click()
  await page.getByRole('button', { name: `${text.pickerChoose}："photo"` }).click()
  const preview = page.getByRole('button', { name: `${text.preview} "photo"`, exact: true })
  await expect(preview).toBeEnabled()
  expect(reads).toBe(0)
  await preview.click()
  const image = page.getByRole('img', { name: text.previewAlt })
  await expect(image).toBeVisible()
  expect(await image.evaluate(async (img: HTMLImageElement) => { await img.decode(); return [img.naturalWidth, img.naturalHeight] })).toEqual([64, 48])
  await noOverflow(page)
  await page.getByRole('textbox', { name: text.description }).fill(caption)
  await page.getByRole('button', { name: text.reviewAttach }).click()
  const review = page.getByRole('alertdialog')
  await expect(review).toContainText(caption)
  await expect(page.locator('img')).toHaveCount(0)
  expect(writes).toEqual([])
  expect(reads).toBe(1)
  await review.getByRole('button', { name: text.confirmAttach }).click()
  await expect(page).toHaveURL(list)
  await expect(page.getByText(text.done, { exact: true })).toBeVisible()
  expect(writes[0]).toMatchObject({ method: 'POST', path: '/api/v1/media/photo/links', proof: '"1"' })
  expect(JSON.parse(writes[0]!.body!)).toMatchObject({ item_id: owner.id, owner_revision: owner.revision, description: caption })
  await page.goto('about:blank')
  await application.restart()
  await page.goto(list)
  const reopen = page.getByRole('button', { name: new RegExp(`^${text.preview} `) })
  await expect(reopen).toBeEnabled()
  expect(reads).toBe(1)
  await reopen.click()
  await expect(page.getByRole('img', { name: caption })).toBeVisible()
  expect(reads).toBe(2)
  expect(writes).toHaveLength(1)
})

for (const mode of ['attach', 'edit'] as const) {
  for (const expired of [false, true]) {
    test(`redacts the ${mode} review on pagehide and requires ${expired ? 'sign-in' : 'explicit continuation'} after BFCache`, async ({ page, application }) => {
      await provision(page, application)
      const create = fixtureWriter(page, application.url)
      const owner = await create('items', { name: '私人測試物品' })
      const link = mode === 'edit' ? await create('media/photo/links', { item_id: owner.id, owner_revision: owner.revision, description: caption }, 1) : undefined
      const path = `/photos/${mode}?owner_type=item&owner_id=${owner.id}${link ? `&link_id=${link.id}` : ''}`
      const diagnostics = await permitBFCache(page, application.url)
      const writes = watchDomainWrites(page, ['/api/v1/media'])
      let reads = 0
      page.on('request', (request) => { if (new URL(request.url()).pathname.startsWith('/api/v1/media')) reads++ })
      await page.goto(path)
      const selection = page.getByRole('textbox', { name: text.mediaID, exact: true })
      if (!link) {
        await selection.fill(JSON.stringify('photo'))
        await page.getByRole('button', { name: text.lookupMedia }).click()
        await expect(page.getByRole('heading', { name: text.selectedMedia })).toBeVisible()
      }
      const description = page.getByRole('textbox', { name: text.description })
      await description.fill('私密未送出說明')
      await page.getByRole('button', { name: link ? text.reviewEdit : text.reviewAttach }).click()
      await expect(page.getByRole('alertdialog')).toContainText('私密未送出說明')
      const initialReads = reads
      await page.evaluate(() => {
        window.addEventListener('pagehide', () => {
          (window as Window & { __mediaRedacted?: boolean }).__mediaRedacted = !document.querySelector('[role="alertdialog"], textarea') &&
            !document.body.textContent?.includes('私密未送出說明') && !document.body.textContent?.includes('私人測試物品')
        }, { once: true })
      })
      await leaveDocument(page, true)
      if (expired) expect((await page.request.post('/api/v1/auth/logout', { headers: await writeContext(page, application.url) })).status()).toBe(200)
      await returnFromBFCache(page, diagnostics)
      expect(await page.evaluate(() => (window as Window & { __mediaRedacted?: boolean }).__mediaRedacted)).toBe(true)
      await expect(page.getByRole('heading', { name: text.restoreTitle })).toBeVisible()
      await expect(page.getByText(expired ? messages.auth.expired : messages.scan.restoreReady)).toBeVisible()
      await expect(page.getByRole('alertdialog')).toHaveCount(0)
      await expect(page.locator('body')).not.toContainText('私密未送出說明')
      expect(reads).toBe(initialReads)
      if (expired) {
        await expect(page.getByRole('button', { name: messages.scan.restoreContinue })).toHaveCount(0)
        await page.getByRole('link', { name: messages.scan.signIn }).click()
        await expect(page).toHaveURL(/\/login$/)
        const state = JSON.stringify(await page.evaluate(() => history.state))
        expect(state).toContain(path)
        expect(state).not.toContain('私密未送出說明')
      } else {
        await page.getByRole('button', { name: messages.scan.restoreContinue }).click()
        if (link) await expect(description).toHaveValue(caption)
        else {
          await expect(selection).toHaveValue('')
          await expect(page.getByRole('heading', { name: text.selectedMedia })).toHaveCount(0)
        }
        await expect(page.getByRole('alertdialog')).toHaveCount(0)
        expect(reads).toBeGreaterThan(initialReads)
      }
      expect(writes).toEqual([])
    })
  }
}

test('rechecks a committed photo edit after BFCache without replaying the held write', async ({ page, application }) => {
  await provision(page, application)
  const create = fixtureWriter(page, application.url)
  const owner = await create('items', { name: '測試物品' })
  const link = await create('media/photo/links', { item_id: owner.id, owner_revision: owner.revision, description: caption }, 1)
  const diagnostics = await permitBFCache(page, application.url)
  const writes = watchDomainWrites(page, ['/api/v1/media'])
  const target = `/api/v1/media/links/${link.id}`
  let release!: () => void, committed!: () => void, delivered!: () => void
  const held = new Promise<void>((resolve) => { release = resolve })
  const received = new Promise<void>((resolve) => { committed = resolve })
  const finished = new Promise<void>((resolve) => { delivered = resolve })
  await page.route((url) => url.pathname === target, async (route) => {
    if (route.request().method() !== 'PATCH') { await route.fallback(); return }
    const response = await route.fetch()
    expect(response.status()).toBe(200)
    committed()
    await held
    try { await route.fulfill({ response }) } catch { /* The suspended request may have been aborted. */ }
    finally { delivered() }
  })
  try {
    await page.goto(`/photos/edit?owner_type=item&owner_id=${owner.id}&link_id=${link.id}`)
    const field = page.getByRole('textbox', { name: text.description })
    await expect(field).toHaveValue(caption)
    await field.fill('已確認的說明')
    await page.getByRole('button', { name: text.reviewEdit }).click()
    await page.getByRole('alertdialog').getByRole('button', { name: text.confirmEdit }).click()
    await received
    await leaveDocument(page, true)
    await returnFromBFCache(page, diagnostics)
    await expect(page.getByText(text.restoreHelp)).toBeVisible()
    release()
    await finished
    await expect(page.getByText(messages.scan.restoreReady)).toBeVisible()
    await expect(page.getByRole('alertdialog')).toHaveCount(0)
    await expect(page.locator('body')).not.toContainText('已確認的說明')
    await page.getByRole('button', { name: messages.scan.restoreContinue }).click()
    await expect(field).toHaveValue('已確認的說明')
    await expect(page.getByRole('alertdialog')).toHaveCount(0)
    expect(writes.map(({ method, path }) => [method, path])).toEqual([['PATCH', target]])
  } finally { release() }
})

function watchPhotoReads(page: Page) {
  const reads: string[] = []
  page.on('request', (request) => {
    const url = new URL(request.url())
    if (url.pathname === '/api/v1/media/links') reads.push(`${url.searchParams.get('owner_type')}:${url.searchParams.get('owner_id')}`)
    else if (url.pathname.startsWith('/api/v1/media')) reads.push(url.pathname)
  })
  return reads
}

test('opens current Item photos from same-name text results without preloading either collection', async ({ page, application }) => {
  await provision(page, application)
  const create = fixtureWriter(page, application.url)
  const name = 'Fixture camera'
  const owner = await create('items', { name }), empty = await create('items', { name })
  const writes = watchDomainWrites(page, ['/api/v1/items', '/api/v1/media'])
  const reads = watchPhotoReads(page)
  const photos = (id: string) => page.getByRole('link', { name: `${text.nav}：${JSON.stringify(id)}`, exact: true })
  const results = async () => {
    const before = reads.length
    await page.goto('/items?q=camera')
    for (const { id } of [owner, empty]) {
      await expect(photos(id)).toHaveAttribute('href', route(id))
      await expect(photos(id)).toHaveAccessibleDescription(name)
    }
    await noOverflow(page)
    expect(reads).toHaveLength(before)
  }
  await results()
  // Attach after search so the destination must read live membership.
  const link = await create('media/photo/links', { item_id: owner.id, owner_revision: owner.revision, description: caption }, 1)
  await photos(owner.id).click()
  const open = page.getByRole('button', { name: `${text.preview} ${JSON.stringify(link.id)}`, exact: true })
  await expect(open).toBeEnabled()
  await expect(page).toHaveURL(route(owner.id))
  expect(JSON.stringify(await page.evaluate(() => history.state))).not.toContain('camera')
  expect(reads).toEqual([`item:${owner.id}`])
  await open.click()
  await expect(page.getByRole('img', { name: caption })).toBeVisible()
  expect(reads).toEqual([`item:${owner.id}`, '/api/v1/media/photo/content'])

  await page.goto('about:blank')
  await application.restart()
  await results()
  await photos(empty.id).click()
  await expect(page.getByRole('heading', { name: text.empty })).toBeVisible()
  await expect(page).toHaveURL(route(empty.id))
  await expect(page.locator('body')).not.toContainText(caption)
  await expect(page.locator('img')).toHaveCount(0)
  expect(reads).toEqual([`item:${owner.id}`, '/api/v1/media/photo/content', `item:${empty.id}`])
  await page.goBack()
  await expect(page).toHaveURL(`${application.url}/items?q=camera`)
  await expect(page.getByRole('searchbox', { name: messages.catalog.search, exact: true })).toHaveValue('camera')
  await photos(owner.id).click()
  await expect(open).toBeEnabled()
  expect(reads.at(-1)).toBe(`item:${owner.id}`)
  expect(reads).toHaveLength(4)
  expect(writes).toEqual([])
})

test('separates individual and Item photos for two Units with the same serial', async ({ page, application }) => {
  await provision(page, application)
  const create = fixtureWriter(page, application.url)
  const item = await create('items', { name: '測試相機' })
  const serial = '000-private-serial'
  const units = `items/${item.id}/units`
  const body = { location_id: null, serial_number: serial }
  const first = await create(units, body, item.revision)
  const currentItem = async () => {
    const reply = await page.request.get(`/api/v1/items/${item.id}`)
    expect(reply.status()).toBe(200)
    return (await reply.json()).revision
  }
  const second = await create(units, body, await currentItem())
  const individual = await create('media/photo/links', { item_unit_id: first.id, owner_revision: first.revision, description: '個體外觀' }, 1)
  const common = await create('media/photo/links', { item_id: item.id, owner_revision: await currentItem(), description: '物品外觀' }, 2)
  const writes = watchDomainWrites(page, ['/api/v1/items', '/api/v1/units', '/api/v1/media'])
  const reads = watchPhotoReads(page)
  const preview = (id: string) => page.getByRole('button', { name: `${text.preview} ${JSON.stringify(id)}`, exact: true })
  async function open(unitID: string, kind: 'item' | 'unit') {
    const before = reads.length
    await page.goto('/scan')
    await page.getByRole('button', { name: unitLookup.open }).click()
    const input = page.getByLabel(unitLookup.input)
    await expect(input).toHaveValue('')
    await input.fill(serial)
    await page.getByRole('button', { name: unitLookup.search }).click()
    const rows = page.getByRole('region', { name: unitLookup.results }).getByRole('listitem')
    await expect(rows).toHaveCount(2)
    const row = rows.filter({ hasText: unitID })
    const unitLink = row.getByRole('link', { name: `${unitLookup.unitPhotos}："${unitID}"`, exact: true })
    const itemLink = row.getByRole('link', { name: `${unitLookup.itemPhotos}："${item.id}"`, exact: true })
    const unitPath = `/photos?owner_type=unit&owner_id=${unitID}`
    await expect(unitLink).toHaveAttribute('href', unitPath)
    await expect(itemLink).toHaveAttribute('href', route(item.id))
    await noOverflow(page)
    expect(reads).toHaveLength(before)
    await (kind === 'item' ? itemLink : unitLink).click()
    await expect(page).toHaveURL(kind === 'item' ? route(item.id) : unitPath)
    expect(JSON.stringify(await page.evaluate(() => history.state))).not.toContain(serial)
  }
  await open(first.id, 'unit')
  await expect(preview(individual.id)).toBeEnabled()
  await expect(preview(common.id)).toHaveCount(0)
  expect(reads).toEqual([`unit:${first.id}`])
  await preview(individual.id).click()
  await expect(page.getByRole('img', { name: '個體外觀' })).toBeVisible()
  await page.goto('about:blank')
  await application.restart()
  await open(second.id, 'unit')
  await expect(page.getByRole('heading', { name: text.empty })).toBeVisible()
  await expect(page.locator('img')).toHaveCount(0)
  await open(second.id, 'item')
  await expect(preview(common.id)).toBeEnabled()
  await expect(preview(individual.id)).toHaveCount(0)
  expect(reads).toEqual([`unit:${first.id}`, '/api/v1/media/photo/content', `unit:${second.id}`, `item:${item.id}`])
  await preview(common.id).click()
  await expect(page.getByRole('img', { name: '物品外觀' })).toBeVisible()
  expect(writes).toEqual([])
})

const barcode = '036000291452'
const route = (id: string) => `/photos?owner_type=item&owner_id=${id}`

async function sharedPhotoChoices(page: Page, create: ReturnType<typeof fixtureWriter>) {
  const name = '同款相機', scan = messages.scan
  const owner = await create('items', { name }), empty = await create('items', { name })
  const rows: { itemID: string; barcodeID: string }[] = []
  for (const item of [owner, empty]) {
    const row = await create(`items/${item.id}/barcodes`, { symbology: 'UPC_A', raw_value: barcode }, item.revision)
    rows.push({ itemID: item.id, barcodeID: row.id })
  }
  const photos = (id: string) => page.getByRole('link', { name: `${text.nav}：${JSON.stringify(name)} ${JSON.stringify(id)}`, exact: true })
  async function lookup() {
    await page.goto('/scan')
    await page.getByRole('combobox', { name: scan.symbology }).selectOption('UPC_A')
    await page.getByRole('textbox', { name: scan.input }).fill(barcode)
    await page.getByRole('button', { name: scan.search }).click()
    const matches = page.getByRole('list', { name: scan.results }).getByRole('listitem')
    await expect(matches).toHaveCount(rows.length)
    for (const { itemID, barcodeID } of rows) {
      const row = matches.filter({ has: photos(itemID) })
      await expect(row).toContainText(`${scan.barcodeID}：${JSON.stringify(barcodeID)}`)
      await expect(photos(itemID)).toHaveAttribute('href', route(itemID))
    }
    await noOverflow(page)
  }
  return { owner, empty, photos, lookup }
}

test('opens only the selected shared barcode Item photos across restart and rejects an expired preview', async ({ page, application }) => {
  await provision(page, application)
  const create = fixtureWriter(page, application.url)
  const { owner, empty, photos, lookup } = await sharedPhotoChoices(page, create)
  const writes = watchDomainWrites(page, ['/api/v1/items', '/api/v1/media', '/api/v1/barcodes'])
  const mediaReads: string[] = []
  const content = '/api/v1/media/photo/content'
  page.on('request', (request) => {
    const path = new URL(request.url()).pathname
    if (path.startsWith('/api/v1/media/')) mediaReads.push(path)
  })
  async function search() {
    const before = mediaReads.length
    await lookup()
    expect(mediaReads).toHaveLength(before)
  }
  await search()
  // A separate authorized write after discovery must be visible on navigation.
  const current = await page.request.get(`/api/v1/items/${owner.id}`)
  expect(current.status()).toBe(200)
  const link = await create('media/photo/links', { item_id: owner.id, owner_revision: (await current.json()).revision, description: caption }, 1)
  const open = page.getByRole('button', { name: `${text.preview} ${JSON.stringify(link.id)}`, exact: true })
  const image = page.getByRole('img', { name: caption })
  const count = () => mediaReads.filter((path) => path === content).length
  for (const prior of [0, 1]) {
    if (prior) {
      await page.goto('about:blank')
      await application.restart()
      await search()
      await photos(empty.id).click()
      await expect(page.getByRole('heading', { name: text.empty })).toBeVisible()
      await expect(page.locator('body')).not.toContainText(caption)
      await expect(page.locator('img')).toHaveCount(0)
      await search()
    }
    await photos(owner.id).click()
    await expect(open).toBeEnabled()
    await expect(page).toHaveURL(route(owner.id))
    expect(JSON.stringify(await page.evaluate(() => history.state))).not.toContain(barcode)
    expect(count()).toBe(prior)
    await open.click()
    await expect(image).toBeVisible()
    expect(await image.evaluate(async (img: HTMLImageElement) => { await img.decode(); return [img.naturalWidth, img.naturalHeight] })).toEqual([64, 48])
    expect(count()).toBe(prior + 1)
  }
  await page.getByRole('button', { name: new RegExp(`^${text.closePreview} `) }).click()
  await expect(image).toHaveCount(0)
  expect((await page.request.post('/api/v1/auth/logout', { headers: await writeContext(page, application.url) })).status()).toBe(200)
  const denied = page.waitForResponse((reply) => new URL(reply.url()).pathname === content)
  await open.click()
  expect((await denied).status()).toBe(401)
  await expect(page.getByRole('heading', { name: messages.auth.loginHeading })).toBeVisible()
  await expect(page.locator('body')).not.toContainText(caption)
  await expect(page.locator('img')).toHaveCount(0)
  const state = JSON.stringify(await page.evaluate(() => history.state))
  expect(state).toContain(route(owner.id))
  expect(state).not.toContain(barcode)
  expect(count()).toBe(3)
  expect(writes).toEqual([])
})

test.describe('encrypted photo recovery', () => {
  test.skip(process.env.HOMEBOX_TEST_ARCHIVE_CLI !== '1', 'Opt in to the local encrypted recovery drill')
  test('requires fresh access and preserves one shared original across all owners and restart', async ({ page, application }) => {
    test.setTimeout(90_000)
    const password = await provision(page, application)
    const create = fixtureWriter(page, application.url)
    const room = await create('locations', { name: '書房', code: 'ROOM' })
    const { owner: camera, empty, photos, lookup } = await sharedPhotoChoices(page, create)
    const current = await page.request.get(`/api/v1/items/${camera.id}`)
    expect(current.status()).toBe(200)
    const unit = await create(`items/${camera.id}/units`, { location_id: room.id }, (await current.json()).revision)
    const owners = [['item', 'items', camera.id], ['unit', 'units', unit.id], ['location', 'locations', room.id]] as const
    const links = []
    for (const [kind, collection, id] of owners) {
      const owner = await page.request.get(`/api/v1/${collection}/${id}`)
      expect(owner.status()).toBe(200)
      const media = await page.request.get('/api/v1/media/photo')
      expect(media.status()).toBe(200)
      const field = kind === 'unit' ? 'item_unit_id' : `${kind}_id`
      const link = await create('media/photo/links', { [field]: id, owner_revision: (await owner.json()).revision, description: caption }, (await media.json()).revision)
      links.push({ kind, id, linkID: link.id })
    }
    const content = '/api/v1/media/photo/content'
    const source = await page.request.get(content)
    expect(source.status()).toBe(200)
    const expected = hash(await source.body())
    await lookup()
    await page.goto('about:blank')
    const verifyCheckpoint = await application.restartFromArchive()
    // The same origin retains the old browser session, but it must no longer
    // authorize barcode discovery, private links or original bytes.
    expect((await page.request.get(`/api/v1/search/barcodes?symbology=UPC_A&value=${barcode}`)).status()).toBe(401)
    expect((await page.request.get(content)).status()).toBe(401)
    expect((await page.request.get('/api/v1/media/photo/links')).status()).toBe(401)
    const writes = watchDomainWrites(page, ['/api/v1/media', '/api/v1/items', '/api/v1/locations', '/api/v1/units', '/api/v1/barcodes'])
    await page.goto('/login')
    await page.getByLabel(new RegExp(`^${messages.auth.username}`)).fill('owner')
    await page.getByLabel(new RegExp(`^${messages.auth.password}`)).fill(password)
    await page.getByRole('button', { name: messages.auth.login, exact: true }).click()
    await expect(page.getByRole('button', { name: messages.auth.logout, exact: true })).toBeVisible()
    for (const restart of [false, true]) {
      if (restart) {
        await page.goto('about:blank')
        await application.restart()
      }
      for (const { kind, id, linkID } of links) {
        if (kind === 'item') {
          await lookup()
          await photos(empty.id).click()
          await expect(page.getByRole('heading', { name: text.empty })).toBeVisible()
          await expect(page.locator('body')).not.toContainText(caption)
          await lookup()
          await photos(id).click()
          await expect(page).toHaveURL(route(id))
        } else {
          await page.goto(`/photos?owner_type=${kind}&owner_id=${id}`)
        }
        const open = page.getByRole('button', { name: `${text.preview} ${JSON.stringify(linkID)}`, exact: true })
        await expect(open).toBeEnabled()
        await expect(page.locator('img')).toHaveCount(0)
        const response = page.waitForResponse((reply) => new URL(reply.url()).pathname === content)
        await open.click()
        const original = await response
        expect(original.status()).toBe(200)
        expect(original.headers()['cache-control']).toBe('no-store')
        expect(hash(await original.body()) === expected).toBe(true)
        const image = page.getByRole('img', { name: caption })
        await expect(image).toBeVisible()
        expect(await image.evaluate(async (img: HTMLImageElement) => { await img.decode(); return [img.naturalWidth, img.naturalHeight] })).toEqual([64, 48])
      }
      verifyCheckpoint()
      expect(writes).toEqual([])
    }
  })
})

for (const kind of ['item', 'unit', 'location'] as const) {
  test(`opens a private ${kind} photo explicitly after restart and clears on logout`, async ({ page, application, context }) => {
    await provision(page, application)
    const create = fixtureWriter(page, application.url)
    let owner = kind === 'location' ? await create('locations', { name: '測試房間', code: 'ROOM' }) : await create('items', { name: '測試物品' })
    if (kind === 'unit') owner = await create(`items/${owner.id}/units`, { location_id: null }, owner.revision)
    const field = kind === 'unit' ? 'item_unit_id' : `${kind}_id`
    await create('media/photo/links', { [field]: owner.id, owner_revision: owner.revision, description: caption }, 1)
    const route = `/photos?owner_type=${kind}&owner_id=${owner.id}`
    const writes = watchDomainWrites(page, ['/api/v1/media', '/api/v1/items', '/api/v1/locations', '/api/v1/units'])
    const open = page.getByRole('button', { name: new RegExp(`^${text.preview} `) })
    const image = page.getByRole('img', { name: caption })
    let reads = 0
    page.on('request', (request) => { if (new URL(request.url()).pathname.endsWith('/content')) reads++ })
    for (const count of [0, 1]) {
      await page.goto(route)
      await expect(open).toBeEnabled()
      expect(reads).toBe(count)
      await expect(image).toHaveCount(0)
      await open.click()
      await expect(image).toBeVisible()
      await expect(image).toHaveAttribute('src', /^blob:/)
      expect(await image.evaluate(async (img: HTMLImageElement) => { await img.decode(); return [img.naturalWidth, img.naturalHeight] })).toEqual([64, 48])
      await noOverflow(page)
      expect(reads).toBe(count + 1)
      if (!count) {
        await page.getByRole('button', { name: new RegExp(`^${text.closePreview} `) }).click()
        await expect(image).toHaveCount(0)
        await page.goto('about:blank')
        await application.restart()
      }
    }
    if (kind === 'item') expect((await new AxeBuilder({ page }).withTags(['wcag2a', 'wcag2aa', 'wcag21aa', 'wcag22aa']).analyze()).violations).toEqual([])
    const other = await context.newPage()
    try {
      await other.goto('/settings/account')
      await other.getByRole('button', { name: messages.auth.logout, exact: true }).click()
      await other.getByRole('alertdialog').getByRole('button', { name: messages.auth.logout, exact: true }).click()
      await expect(other.getByText(messages.auth.logoutDone)).toBeVisible()
      await expect(page.getByText(text.sessionClearedHelp)).toBeVisible()
      await expect(page.locator('body')).not.toContainText(caption)
      await expect(page.locator('img')).toHaveCount(0)
    } finally { await other.close() }
    expect(reads).toBe(2)
    expect(writes).toEqual([])
  })
}
