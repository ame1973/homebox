import { createHash } from 'node:crypto'
import AxeBuilder from '@axe-core/playwright'
import type { Page } from '@playwright/test'
import { messages } from '../../src/lib/messages.ts'
import { test, expect, type Application } from './auth-fixture.ts'
import { noOverflow, provision, writeContext } from './domain-helpers.ts'

const text = messages.capture, media = messages.media
const png = Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAIAAAADCAYAAAC56t6BAAAAHElEQVR4nAXBAQEAMAjAIHwyo9l8B5EcqnhhtB+Pawm7X97uPgAAAABJRU5ErkJggg==', 'base64')
const button = (page: Page, name: string) => page.getByRole('button', { name, exact: true })
test.use({ trace: 'off', screenshot: 'off', video: 'off', launchOptions: { args: ['--use-fake-device-for-media-stream', '--use-fake-ui-for-media-stream'] }, permissions: ['camera'] })

async function prepare(page: Page, application: Application, camera = false) {
  const password = await provision(page, application)
  const item = await page.request.post('/api/v1/items', { headers: await writeContext(page, application.url), data: { name: '測試相機' } })
  expect(item.status()).toBe(200)
  const { id } = await item.json()
  const path = `/photos?owner_type=item&owner_id=${id}`
  await page.goto(path)
  await page.getByRole('link', { name: media.capture }).click()
  if (camera) {
    await button(page, messages.scan.cameraStart).click()
    await expect.poll(() => page.getByLabel(messages.scan.cameraVideo).evaluate((element: HTMLVideoElement) => element.videoWidth)).toBeGreaterThan(0)
    await button(page, text.take).click()
  } else await page.getByLabel(text.fileInput).setInputFiles({ name: 'private.png', mimeType: 'image/png', buffer: png })
  await page.getByRole('textbox', { name: text.description }).fill('已旋轉的照片')
  await button(page, text.rotateRight).click()
  await button(page, text.setCover).click()
  await button(page, text.showOutput).click()
  await button(page, text.prepareSave).click()
  await expect(button(page, text.confirmUpload)).toBeEnabled()
  return { path, password, itemID: id }
}

test('warns before file selection when storage is unavailable and keeps local editing on recheck', async ({ page, application }) => {
  await provision(page, application)
  const writes: string[] = []
  page.on('request', request => {
    if (request.method() !== 'GET' && new URL(request.url()).pathname.startsWith('/api/v1/media')) writes.push(request.method())
  })
  await page.goto('/photos/capture?owner_type=item&owner_id=fixture')
  await expect(page.getByText(text.storageOff)).toBeVisible()
  await expect(button(page, messages.scan.cameraStart)).toBeEnabled()
  await page.getByLabel(text.fileInput).setInputFiles({ name: 'local.png', mimeType: 'image/png', buffer: png })
  await page.getByRole('textbox', { name: text.description }).fill('仍在編輯')
  await button(page, text.showOutput).click()
  await expect(page.getByRole('img', { name: text.outputImage })).toBeVisible()
  await expect(button(page, text.prepareSave)).toBeDisabled()
  const check = page.waitForResponse(reply => reply.url().endsWith('/api/v1/system/media-recovery'))
  await button(page, text.checkStorage).click()
  expect((await check).status()).toBe(200)
  await expect(page.getByText(text.storageOff)).toBeVisible()
  await expect(button(page, text.prepareSave)).toBeDisabled()
  await expect(page.getByRole('textbox', { name: text.description })).toHaveValue('仍在編輯')
  expect(writes).toHaveLength(0)
})

test('a healthy recovery snapshot does not override a disabled upload route', async ({ page, application }) => {
  await page.route('**/api/v1/system/media-recovery', route => route.fulfill({ json: { phase: 'idle', completed: 0, saturated: false, failure: '' } }))
  await prepare(page, application)
  await button(page, text.confirmUpload).click()
  await expect(page.getByText(text.uploadDisabled)).toBeVisible()
  await button(page, text.returnEdit).click()
  await expect(page.getByRole('textbox', { name: text.description })).toHaveValue('已旋轉的照片')
})

test.describe('reviewed capture', () => {
  test.use({ mediaUploads: true })

  test('keeps keyboard focus through both reviews and returns to editing without a link', async ({ page, application }) => {
    const writes: string[] = []
    page.on('request', request => {
      const path = new URL(request.url()).pathname
      if (request.method() !== 'GET' && path.startsWith('/api/v1/media')) writes.push(`${request.method()} ${path}`)
    })
    await prepare(page, application)
    await page.locator('html').evaluate(element => { element.style.fontSize = '200%' })
    async function review(title: string) {
      const region = page.getByRole('region', { name: title, exact: true })
      await expect(region.getByRole('heading', { name: title })).toBeFocused()
      for (const colorScheme of ['light', 'dark'] as const) {
        await page.emulateMedia({ colorScheme })
        await expect(page.locator('html')).toHaveAttribute('data-theme', colorScheme)
        await noOverflow(page)
        for (const action of await region.getByRole('button').all()) {
          expect(await action.evaluate(el => el.scrollWidth <= el.clientWidth && el.clientHeight >= 48)).toBe(true)
        }
        expect((await new AxeBuilder({ page }).withTags(['wcag2a', 'wcag2aa', 'wcag21aa', 'wcag22aa']).analyze()).violations).toEqual([])
      }
    }
    async function tab(name: string, key = 'Tab') {
      await expect(button(page, name)).toBeEnabled()
      await page.keyboard.press(key)
      await expect(button(page, name)).toBeFocused()
    }
    async function returnToEditor() {
      await page.keyboard.press('Enter')
      await expect(page.getByRole('heading', { name: `${text.selected}：${text.photo} 1` })).toBeFocused()
      await expect(page.getByRole('textbox', { name: text.description })).toHaveValue('已旋轉的照片')
      await expect(button(page, text.clearCover)).toHaveAttribute('aria-pressed', 'true')
    }
    await review(text.uploadTitle)
    await tab(text.confirmUpload)
    await tab(text.returnEdit)
    await returnToEditor()
    await tab(text.showOutput)
    await page.keyboard.press('Enter')
    await tab(text.prepareSave)
    await page.keyboard.press('Enter')
    await expect(page.getByRole('heading', { name: text.uploadTitle })).toBeFocused()
    await tab(text.confirmUpload)
    expect(writes).toEqual([])
    const upload = page.waitForResponse(response => response.url().endsWith('/api/v1/media') && response.request().method() === 'POST')
    await page.keyboard.press('Enter')
    const image = await (await upload).json()
    await review(text.uploaded)
    await tab(text.reviewLink)
    await page.keyboard.press('Enter')
    await review(media.attachReviewTitle)
    await tab(media.confirmAttach)
    await tab(text.skipLink)
    await tab(media.confirmAttach, 'Shift+Tab')
    await tab(text.skipLink)
    await returnToEditor()
    expect(writes).toEqual(['POST /api/v1/media'])
    const links = await page.request.get(`/api/v1/media/${image.id}/links`)
    expect(links.status()).toBe(200)
    expect((await links.json()).data).toEqual([])
  })

  test('falls back to the file picker after camera denial and reopens the reviewed photo after restart', async ({ page, application }) => {
    await provision(page, application)
    const item = await page.request.post('/api/v1/items', { headers: await writeContext(page, application.url), data: { name: '相機備援測試' } })
    expect(item.status()).toBe(200)
    const { id } = await item.json()
    const scope = `?owner_type=item&owner_id=${id}`
    // Restrict this document only; do not replace getUserMedia or the upload service.
    await page.route(url => url.pathname === '/photos/capture', async route => {
      const response = await route.fetch()
      await route.fulfill({ response, headers: { ...response.headers(), 'permissions-policy': 'camera=()' } })
    })
    const writes: string[] = []
    let choosers = 0
    page.on('filechooser', () => { choosers++ })
    page.on('request', request => {
      const path = new URL(request.url()).pathname
      if (path.startsWith('/api/v1/media') && request.method() !== 'GET') writes.push(path)
    })
    await page.goto(`/photos/capture${scope}`)
    await button(page, messages.scan.cameraStart).click()
    await expect(page.getByText(messages.scan.cameraErrors['permission-denied'])).toBeVisible()
    await expect(page.getByLabel(messages.scan.cameraVideo)).toHaveCount(0)
    await noOverflow(page)
    expect(choosers).toBe(0)
    const chooser = page.waitForEvent('filechooser')
    await button(page, text.fileFallback).click()
    await (await chooser).setFiles({ name: 'private.png', mimeType: 'image/png', buffer: png })
    const description = '選檔備援照片'
    await page.getByRole('textbox', { name: text.description }).fill(description)
    await button(page, text.showOutput).click()
    await button(page, text.prepareSave).click()
    await expect(page.getByRole('region', { name: text.uploadTitle })).toContainText(JSON.stringify(id))
    expect(writes).toHaveLength(0)
    await button(page, text.confirmUpload).click()
    await button(page, text.reviewLink).click()
    await expect(page.getByRole('region', { name: media.attachReviewTitle })).toContainText(JSON.stringify(id))
    expect(writes).toEqual(['/api/v1/media'])
    const pending = page.waitForResponse(reply => reply.request().method() === 'POST' && reply.url().endsWith('/links'))
    await button(page, media.confirmAttach).click()
    const link = await (await pending).json()
    expect(link).toMatchObject({ owner_type: 'item', owner_id: id, description })
    await expect(page.getByText(text.linked)).toBeVisible()
    await page.goto('about:blank')
    await application.restart()
    await page.goto(`/photos${scope}`)
    const content = page.waitForResponse(reply => reply.url().endsWith(`/api/v1/media/${link.media_id}/content`))
    await button(page, `${media.preview} ${JSON.stringify(link.id)}`).click()
    expect((await content).status()).toBe(200)
    const image = page.getByRole('img', { name: description })
    expect(await image.evaluate(async (img: HTMLImageElement) => { await img.decode(); return [img.naturalWidth, img.naturalHeight] })).toEqual([2, 3])
    expect(choosers).toBe(1)
    expect(writes).toEqual(['/api/v1/media', `/api/v1/media/${link.media_id}/links`])
  })

  for (const kind of ['unit', 'location'] as const) test(`saves to the exact ${kind} and reopens from its detail page without linking related owners`, async ({ page, application }) => {
    await provision(page, application)
    async function create(path: string, data: object, revision?: number) {
      const response = await page.request.post(`/api/v1/${path}`, { headers: await writeContext(page, application.url, revision), data })
      expect(response.status()).toBe(200)
      return response.json()
    }
    const room = await create('locations', { name: '器材收納', code: 'GEAR-ROOM', kind: 'room' })
    const box = await create('locations', { name: room.name, code: 'GEAR-BOX', kind: 'box', parent_id: room.id }, room.revision)
    const item = await create('items', { name: '測試相機' })
    const unit = await create(`items/${item.id}/units`, { location_id: box.id, serial_number: '0009' }, item.revision)
    const owner = kind === 'unit' ? unit : box
    const label = kind === 'unit' ? JSON.stringify(unit.asset_code) : `${JSON.stringify(box.name)} (${JSON.stringify(box.code)})`
    const description = kind === 'unit' ? '個體外觀' : '收納盒外觀'
    const path = `/photos?owner_type=${kind}&owner_id=${owner.id}`
    const writes: string[] = []
    page.on('request', request => {
      const url = new URL(request.url())
      if (url.pathname.startsWith('/api/v1/media') && request.method() !== 'GET') writes.push(url.pathname)
    })
    async function openPhotos() {
      await page.goto(`/${kind === 'unit' ? 'units' : 'locations'}/${owner.id}`)
      const photos = page.getByRole('link', { name: media.nav, exact: true })
      await expect(photos).toHaveAttribute('href', path)
      await photos.click()
      await expect(page).toHaveURL(application.url + path)
    }
    await openPhotos()
    await page.getByRole('link', { name: media.capture }).click()
    await page.getByLabel(text.fileInput).setInputFiles({ name: 'private.png', mimeType: 'image/png', buffer: png })
    await page.getByRole('textbox', { name: text.description }).fill(description)
    await button(page, text.showOutput).click()
    await button(page, text.prepareSave).click()
    const upload = page.getByRole('region', { name: text.uploadTitle })
    await expect(upload).toContainText(label)
    await expect(upload).toContainText(JSON.stringify(owner.id))
    expect(writes).toHaveLength(0)
    await button(page, text.confirmUpload).click()
    await button(page, text.reviewLink).click()
    const review = page.getByRole('region', { name: media.attachReviewTitle })
    await expect(review).toContainText(label)
    await expect(review).toContainText(JSON.stringify(owner.id))
    await expect(review).not.toContainText(room.code)
    await noOverflow(page)
    const pending = page.waitForResponse(response => response.request().method() === 'POST' && response.url().endsWith('/links'))
    await button(page, media.confirmAttach).click()
    const response = await pending
    expect(response.status()).toBe(200)
    const link = await response.json()
    expect(link).toMatchObject({ owner_type: kind, owner_id: owner.id, description, revision: 1 })
    await expect(page.getByText(text.linked)).toBeVisible()
    await page.goto('about:blank')
    await application.restart()
    await openPhotos()
    await button(page, `${media.preview} ${JSON.stringify(link.id)}`).click()
    const image = page.getByRole('img', { name: description })
    expect(await image.evaluate(async (img: HTMLImageElement) => { await img.decode(); return [img.naturalWidth, img.naturalHeight] })).toEqual([2, 3])
    for (const [type, id] of [['item', item.id], ['location', room.id], kind === 'unit' ? ['location', box.id] : ['unit', unit.id]]) {
      const links = await page.request.get(`/api/v1/media/links?owner_type=${type}&owner_id=${id}`)
      expect(links.status()).toBe(200)
      expect(await links.json()).toEqual({ data: [], next_cursor: null })
    }
    expect(writes).toEqual(['/api/v1/media', `/api/v1/media/${link.media_id}/links`])
  })

  test('finds a deferred upload after restart and attaches it without uploading again', async ({ page, application }) => {
    const writes: string[] = [], previews: string[] = []
    page.on('request', request => {
      const path = new URL(request.url()).pathname
      if (!path.startsWith('/api/v1/media')) return
      if (request.method() !== 'GET') writes.push(`${request.method()} ${path}`)
      else if (path.endsWith('/content')) previews.push(path)
    })
    const { path, itemID, password } = await prepare(page, application)
    const upload = page.waitForResponse(reply => reply.url().endsWith('/api/v1/media') && reply.request().method() === 'POST')
    await button(page, text.confirmUpload).click()
    const receipt = await upload
    expect(receipt.status()).toBe(200)
    const image = await receipt.json()
    const content = `/api/v1/media/${image.id}/content`, links = `/api/v1/media/${image.id}/links`
    await expect(page.getByText(text.uploadedHelp)).toBeVisible()
    await expect(page.getByRole('region', { name: text.uploaded })).toContainText(JSON.stringify(image.id))
    await button(page, text.skipLink).click()
    await page.getByRole('link', { name: text.back }).click()
    await page.getByRole('alertdialog').getByRole('button', { name: text.leave, exact: true }).click()
    await expect(page.getByRole('heading', { name: media.empty })).toBeVisible()
    await page.goto('about:blank')
    expect((await page.request.post('/api/v1/auth/logout', { headers: await writeContext(page, application.url) })).status()).toBe(200)
    await application.restart()
    for (const url of ['/api/v1/media', content, links]) expect((await page.request.get(url)).status()).toBe(401)

    await page.goto(path)
    await page.getByLabel(new RegExp(`^${messages.auth.username}`)).fill('owner')
    await page.getByLabel(new RegExp(`^${messages.auth.password}`)).fill(password)
    await button(page, messages.auth.login).click()
    await expect(page.getByRole('heading', { name: media.empty })).toBeVisible()
    await page.getByRole('link', { name: media.attach, exact: true }).click()
    await page.getByText(media.picker, { exact: true }).click()
    await button(page, `${media.pickerChoose}：${JSON.stringify(image.id)}`).click()
    await expect(page.getByText(`${media.membershipCount}0`, { exact: true })).toBeVisible()
    const description = page.getByRole('textbox', { name: media.description })
    await expect(description).toHaveValue('')
    await noOverflow(page)
    async function preview(id: string, alt: string) {
      const pending = page.waitForResponse(application.url + content)
      await button(page, `${media.preview} ${JSON.stringify(id)}`).click()
      const response = await pending
      expect(response.status()).toBe(200)
      expect(response.headers()['cache-control']).toBe('no-store')
      expect(createHash('sha256').update(await response.body()).digest('hex') === image.sha256).toBe(true)
      const photo = page.getByRole('img', { name: alt, exact: true })
      await expect(photo).toBeVisible()
      expect(await photo.evaluate(async (node: HTMLImageElement) => {
        await node.decode(); return [node.naturalWidth, node.naturalHeight]
      })).toEqual([3, 2])
    }
    expect(previews).toEqual([])
    await preview(image.id, media.previewAlt)
    await description.fill('重啟後新增的說明')
    await button(page, media.reviewAttach).click()
    const dialog = page.getByRole('alertdialog')
    await expect(dialog).toContainText(JSON.stringify(itemID))
    await expect(dialog).toContainText(JSON.stringify(image.id))
    await expect(page.locator('img')).toHaveCount(0)
    expect(writes).toEqual(['POST /api/v1/media'])
    const attach = page.waitForResponse(reply => reply.url().endsWith(links) && reply.request().method() === 'POST')
    await dialog.getByRole('button', { name: media.confirmAttach }).click()
    const result = await attach
    expect(result.status()).toBe(200)
    expect(result.request().headers()['if-match']).toBe(JSON.stringify(String(image.revision)))
    const uploadKey = receipt.request().headers()['idempotency-key'], linkKey = result.request().headers()['idempotency-key']
    expect(uploadKey && linkKey && uploadKey !== linkKey).toBe(true)
    expect(result.request().postDataJSON()).toEqual({ item_id: itemID, owner_revision: 1, description: '重啟後新增的說明', is_cover: false, sort_order: 0 })
    const link = await result.json()
    await expect(page).toHaveURL(application.url + path)
    await expect(page.getByText(media.done, { exact: true })).toBeVisible()
    await page.goto('about:blank')
    await application.restart()
    await page.goto(path)
    await expect(page.getByRole('button', { name: /^查看照片 / })).toHaveCount(1)
    expect(previews).toEqual([content])
    await preview(link.id, '重啟後新增的說明')
    expect(previews).toEqual([content, content])
    expect(writes).toEqual(['POST /api/v1/media', `POST ${links}`])
    const current = await page.request.get(links)
    expect(current.status()).toBe(200)
    const membership = await current.json()
    expect(membership.next_cursor).toBeNull()
    expect(membership.data).toHaveLength(1)
    expect(membership.data[0]).toMatchObject({ id: link.id, media_id: image.id, owner_type: 'item', owner_id: itemID })
  })

  test('does not silently rebase a stale link or upload again', async ({ page, application }) => {
    const { path } = await prepare(page, application)
    const upload = page.waitForResponse(response => response.url().endsWith('/api/v1/media') && response.request().method() === 'POST')
    await button(page, text.confirmUpload).click()
    const image = await (await upload).json()
    await button(page, text.reviewLink).click()
    await expect(button(page, media.confirmAttach)).toBeEnabled()
    const links = `/api/v1/media/${image.id}/links`
    const other = await page.request.post(links, { headers: await writeContext(page, application.url, image.revision),
      data: { item_id: new URL(path, application.url).searchParams.get('owner_id'), owner_revision: 1 } })
    expect(other.status()).toBe(200)
    await button(page, media.confirmAttach).click()
    await expect(page.getByText(text.stale)).toBeVisible()
    await expect(button(page, media.confirmAttach)).toHaveCount(0)
    await button(page, text.reviewLink).click()
    await expect(page.getByText(media.alreadyLinked)).toBeVisible()
    await button(page, text.skipLink).click()
    await expect(page.getByRole('textbox', { name: text.description })).toHaveValue('已旋轉的照片')
    expect((await (await page.request.get(links)).json()).data).toHaveLength(1)
  })

  test('hiding the page discards an uncertain upload and never sends a link', async ({ page, application }) => {
    await prepare(page, application)
    let uploads = 0
    await page.route('**/api/v1/media', async route => {
      uploads++
      expect((await route.fetch()).status()).toBe(200)
      await route.abort('failed')
    })
    await button(page, text.confirmUpload).click()
    await expect(page.getByText(text.uncertain)).toBeVisible()
    await page.evaluate(() => {
      for (const value of ['hidden', 'visible']) {
        Object.defineProperty(document, 'visibilityState', { configurable: true, value })
        document.dispatchEvent(new Event('visibilitychange'))
      }
    })
    await expect(page.getByText(text.backgroundCleared)).toBeVisible()
    await expect(button(page, text.retryOriginal)).toHaveCount(0)
    await expect(page.getByRole('img', { name: text.outputImage })).toHaveCount(0)
    const photos = (await (await page.request.get('/api/v1/media')).json()).data
    expect(photos).toHaveLength(1)
    expect((await (await page.request.get(`/api/v1/media/${photos[0].id}/links`)).json()).data).toHaveLength(0)
    expect(uploads).toBe(1)
  })

  for (const camera of [false, true]) test(camera ? 'saves a synthetic camera frame and reopens it' : 'recovers lost upload and attachment replies and reopens the rotated PNG', async ({ page, application }) => {
    const keys: string[] = [], statuses: number[] = []
    await page.route(url => url.pathname.startsWith('/api/v1/media'), async route => {
      const request = route.request()
      if (request.method() !== 'POST') return route.continue()
      const key = request.headers()['idempotency-key']!
      const lose = !camera && !keys.includes(key)
      keys.push(key)
      const response = await route.fetch()
      statuses.push(response.status())
      if (lose) await route.abort('failed')
      else await route.fulfill({ response })
    })
    const { path } = await prepare(page, application, camera)
    await noOverflow(page)
    await button(page, text.returnEdit).click()
    await button(page, text.showOutput).click()
    await button(page, text.prepareSave).click()
    expect(keys).toHaveLength(0)
    await button(page, text.confirmUpload).click()
    if (!camera) {
      await expect(page.getByText(text.uncertain)).toBeVisible()
      await page.getByRole('link', { name: text.back }).click()
      await button(page, text.stay).click()
      // A new status after reconnect must not replace or replay the uncertain upload.
      const status = '**/api/v1/system/media-recovery'
      await page.route(status, route => route.fulfill({ json: { phase: 'blocked', completed: 0, saturated: false, failure: 'recovery-failed' } }))
      await page.context().setOffline(true)
      await expect(page.getByText(text.offline, { exact: true })).toBeVisible()
      await page.context().setOffline(false)
      await expect(page.getByText(text.storageBlocked)).toBeVisible()
      await expect(button(page, text.retryOriginal)).toBeDisabled()
      await page.unroute(status)
      await button(page, text.checkStorage).click()
      await expect(button(page, text.retryOriginal)).toBeEnabled()
      expect(keys).toHaveLength(1)
      await button(page, text.retryOriginal).click()
    }
    await expect(page.getByText(text.uploaded)).toBeVisible()
    await button(page, text.reviewLink).click()
    const heading = page.getByRole('heading', { name: media.attachReviewTitle })
    await expect(heading).toBeFocused()
    await noOverflow(page)
    expect(keys).toHaveLength(camera ? 1 : 2)
    await page.keyboard.press('Tab')
    await expect(button(page, media.confirmAttach)).toBeFocused()
    await page.keyboard.press('Enter')
    if (!camera) {
      await expect(page.getByText(text.uncertain)).toBeVisible()
      await expect(heading).toBeFocused()
      await button(page, text.retryOriginal).click()
    }
    await expect(page.getByText(text.linked)).toBeVisible()
    expect(new Set(keys).size).toBe(2)
    expect(statuses).toEqual(camera ? [200, 200] : [200, 200, 200, 200])
    await page.getByRole('link', { name: text.back }).click()
    await expect(page.getByRole('button', { name: /^查看照片 / })).toHaveCount(1)
    await page.goto('about:blank')
    await application.restart()
    await page.goto(path)
    await page.getByRole('button', { name: /^查看照片 / }).click()
    const dimensions = await page.getByRole('img', { name: '已旋轉的照片' }).evaluate(async (img: HTMLImageElement) => {
      await img.decode(); return [img.naturalWidth, img.naturalHeight]
    })
    if (camera) expect(dimensions[0]).toBeGreaterThan(0)
    else expect(dimensions).toEqual([3, 2])
    expect(keys).toHaveLength(camera ? 2 : 4)
  })
})
