import type { Page } from '@playwright/test'
import { messages } from '../../src/lib/messages.ts'
import { test, expect, type Application } from './auth-fixture.ts'
import { noOverflow, provision, writeContext } from './domain-helpers.ts'

const text = messages.capture, media = messages.media
const png = Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAIAAAADCAYAAAC56t6BAAAAHElEQVR4nAXBAQEAMAjAIHwyo9l8B5EcqnhhtB+Pawm7X97uPgAAAABJRU5ErkJggg==', 'base64')
const button = (page: Page, name: string) => page.getByRole('button', { name, exact: true })
test.use({ trace: 'off', screenshot: 'off', video: 'off', launchOptions: { args: ['--use-fake-device-for-media-stream', '--use-fake-ui-for-media-stream'] }, permissions: ['camera'] })

async function prepare(page: Page, application: Application, camera = false) {
  await provision(page, application)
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
  return path
}

test('disabled upload explains the rejection without losing the album', async ({ page, application }) => {
  await prepare(page, application)
  await button(page, text.confirmUpload).click()
  await expect(page.getByText(text.uploadDisabled)).toBeVisible()
  await button(page, text.returnEdit).click()
  await expect(page.getByRole('textbox', { name: text.description })).toHaveValue('已旋轉的照片')
})

test.describe('reviewed capture', () => {
  test.use({ mediaUploads: true })
  test('does not silently rebase a stale link or upload again', async ({ page, application }) => {
    const path = await prepare(page, application)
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
    const path = await prepare(page, application, camera)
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
      expect(keys).toHaveLength(1)
      await button(page, text.retryOriginal).click()
    }
    await expect(page.getByText(text.uploaded)).toBeVisible()
    await button(page, text.reviewLink).click()
    await expect(page.getByRole('heading', { name: media.attachReviewTitle })).toBeVisible()
    await noOverflow(page)
    expect(keys).toHaveLength(camera ? 1 : 2)
    await button(page, media.confirmAttach).click()
    if (!camera) {
      await expect(page.getByText(text.uncertain)).toBeVisible()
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
