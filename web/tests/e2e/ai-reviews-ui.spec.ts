import AxeBuilder from '@axe-core/playwright'
import { messages } from '../../src/lib/messages.ts'
import { quoteExactText } from '../../src/lib/text-literal.ts'
import { test, expect } from './auth-fixture.ts'
import { noOverflow, provision, watchDomainWrites } from './domain-helpers.ts'

const text = messages.aiReviews
const candidate = { id: 'review-1', revision: 7, item_id: 'item-1', field_key: 'keyword', raw_value: '<script>private candidate</script>',
  corrected_value: null, state: 'needs_review', media_id: null, source_job_id: null, effective_value: null,
  confidence: null, model_id: null, reviewed_at: null }

test.use({ trace: 'off', screenshot: 'off', video: 'off' })

test('reads the actual empty list and withholds invalid private responses without making decisions', async ({ page, context, application }) => {
  await provision(page, application)
  const methods: string[] = []
  page.on('request', (request) => { if (new URL(request.url()).pathname === '/api/v1/ai/reviews') methods.push(request.method()) })
  const writes = watchDomainWrites(page, ['/api/v1/ai/reviews'])
  await page.goto('/settings')
  await page.getByRole('list').getByRole('link', { name: new RegExp(messages.settings.reviews) }).click()
  await expect(page.getByText(text.empty)).toBeVisible()
  await expect(page.getByText(text.privacyHelp)).toBeVisible()
  const reviewRoute = (url: URL) => url.pathname === '/api/v1/ai/reviews'
  await page.route(reviewRoute, async (route) => {
    await route.fulfill({ status: 200, json: { data: [{ ...candidate, extra: 'private server detail' }], next_cursor: null } })
  })
  await page.getByRole('button', { name: text.refresh }).click()
  await expect(page.getByRole('alert')).toContainText(text.readError)
  await expect(page.locator('body')).not.toContainText('private server detail')
  await page.unroute(reviewRoute)
  await page.route(reviewRoute, async (route) => {
    await route.fulfill({ status: 200, json: { data: [candidate], next_cursor: null } })
  })
  await page.getByRole('button', { name: text.refresh }).click()
  await expect(page.getByText(quoteExactText(candidate.raw_value))).toBeVisible()
  await expect(page.locator('script').filter({ hasText: 'private candidate' })).toHaveCount(0)
  await page.getByRole('combobox', { name: text.filter }).selectOption('needs_review')
  await expect(page.getByText(quoteExactText(candidate.raw_value))).toBeVisible()
  await context.setOffline(true)
  await expect(page.getByText(text.offlineHelp)).toBeVisible()
  await expect(page.getByText(quoteExactText(candidate.raw_value))).toHaveCount(0)
  await context.setOffline(false)
  await expect(page.getByText(quoteExactText(candidate.raw_value))).toBeVisible()
  expect(methods.length).toBeGreaterThanOrEqual(4)
  expect(methods.every((method) => method === 'GET')).toBe(true)
  expect(writes).toEqual([])
})

test('keeps long candidate text accessible at 320px and 200% text in both themes', async ({ page, application }) => {
  await provision(page, application)
  const longText = '家'.repeat(2000)
  await page.route((url) => url.pathname === '/api/v1/ai/reviews', async (route) => {
    await route.fulfill({ status: 200, json: { data: [{ ...candidate, raw_value: longText }], next_cursor: null } })
  })
  await page.setViewportSize({ width: 320, height: 568 })
  await page.goto('/ai/reviews')
  await expect(page.getByText(quoteExactText(longText))).toBeVisible()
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
