import AxeBuilder from '@axe-core/playwright'
import { messages } from '../../src/lib/messages.ts'
import { quoteExactText } from '../../src/lib/text-literal.ts'
import { test, expect } from './auth-fixture.ts'
import { noOverflow, provision, watchDomainWrites } from './domain-helpers.ts'

const text = messages.aiJobs
const instant = '2026-11-27T00:00:00.123456789Z'
const job = { id: 'job-1', kind: 'ocr', status: 'failed', item_id: 'item-1', media_id: null, model_id: null,
  model_revision: null, content_sha256: null, attempts: 2, priority: -1, available_at: instant,
  lease_expires_at: null, created_at: instant, updated_at: instant, has_error_message: true }

test.use({ trace: 'off', screenshot: 'off', video: 'off' })

test('reads actual empty queue and withholds invalid responses without changing jobs', async ({ page, context, application }) => {
  await provision(page, application)
  const methods: string[] = []
  page.on('request', (request) => { if (new URL(request.url()).pathname === '/api/v1/ai/jobs') methods.push(request.method()) })
  const writes = watchDomainWrites(page, ['/api/v1/ai/jobs'])
  await page.goto('/settings')
  await page.getByRole('list').getByRole('link', { name: new RegExp(messages.settings.jobs) }).click()
  await expect(page.getByText(text.empty)).toBeVisible()
  await expect(page.getByText(text.pageHelp)).toBeVisible()
  const jobRoute = (url: URL) => url.pathname === '/api/v1/ai/jobs'
  await page.route(jobRoute, async (route) => {
    await route.fulfill({ status: 200, json: { data: [{ ...job, error_message: 'private worker message' }], next_cursor: null } })
  })
  await page.getByRole('button', { name: text.refresh }).click()
  await expect(page.getByRole('alert')).toContainText(text.readError)
  await expect(page.locator('body')).not.toContainText('private worker message')
  await page.unroute(jobRoute)
  await page.route(jobRoute, async (route) => {
    await route.fulfill({ status: 200, json: { data: [job], next_cursor: null } })
  })
  await page.getByRole('button', { name: text.refresh }).click()
  await expect(page.getByText(quoteExactText(job.id))).toBeVisible()
  await expect(page.getByText(text.errorRecorded)).toBeVisible()
  await page.getByRole('combobox', { name: text.filter }).selectOption('failed')
  await expect(page.getByText(quoteExactText(job.id))).toBeVisible()
  await context.setOffline(true)
  await expect(page.getByText(text.offlineHelp)).toBeVisible()
  await expect(page.getByText(quoteExactText(job.id))).toHaveCount(0)
  await expect(page.getByRole('button', { name: text.refresh })).toBeDisabled()
  await context.setOffline(false)
  await expect(page.getByText(quoteExactText(job.id))).toBeVisible()
  expect(methods.length).toBeGreaterThanOrEqual(4)
  expect(methods.every((method) => method === 'GET')).toBe(true)
  expect(writes).toEqual([])
})

test('keeps exact retained claims accessible at 320px and 200% text in both themes', async ({ page, application }) => {
  await provision(page, application)
  const longID = '家'.repeat(128)
  await page.route((url) => url.pathname === '/api/v1/ai/jobs', async (route) => {
    await route.fulfill({ status: 200, json: { data: [{ ...job, id: longID, model_id: longID, model_revision: longID,
      content_sha256: 'a'.repeat(64), lease_expires_at: instant }], next_cursor: null } })
  })
  await page.setViewportSize({ width: 320, height: 568 })
  await page.goto('/settings/ai-jobs')
  await expect(page.getByText(quoteExactText(longID)).first()).toBeVisible()
  await page.locator('html').evaluate((element) => { element.style.fontSize = '200%' })
  for (const colorScheme of ['light', 'dark'] as const) {
    await page.emulateMedia({ colorScheme }); await expect(page.locator('html')).toHaveAttribute('data-theme', colorScheme)
    await noOverflow(page)
    for (const button of await page.getByRole('main').getByRole('button').all()) {
      expect(await button.evaluate((element) => element.scrollWidth <= element.clientWidth)).toBe(true)
      expect((await button.boundingBox())?.height).toBeGreaterThanOrEqual(44)
    }
    expect((await new AxeBuilder({ page }).withTags(['wcag2a', 'wcag2aa', 'wcag21aa', 'wcag22aa']).analyze()).violations).toEqual([])
  }
})
