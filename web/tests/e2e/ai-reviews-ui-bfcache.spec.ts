import { messages } from '../../src/lib/messages.ts'
import { quoteExactText } from '../../src/lib/text-literal.ts'
import { test, expect } from './auth-fixture.ts'
import { leaveDocument, permitBFCache, returnFromBFCache } from './bfcache-helpers.ts'
import { provision, watchDomainWrites } from './domain-helpers.ts'

const text = messages.aiReviews
const candidate = { id: 'review-1', revision: 7, item_id: 'item-1', field_key: 'keyword', raw_value: 'private candidate text',
  corrected_value: null, state: 'needs_review', media_id: null, source_job_id: null, effective_value: null,
  confidence: null, model_id: null, reviewed_at: null }

test.use({ launchOptions: { channel: 'chromium', ignoreDefaultArgs: ['--disable-back-forward-cache'] }, trace: 'off', screenshot: 'off', video: 'off' })

test('redacts the private review page through actual BFCache and rechecks the session before rereading', async ({ page, application }) => {
  await provision(page, application)
  const diagnostics = await permitBFCache(page, application.url), writes = watchDomainWrites(page, ['/api/v1/ai/reviews'])
  await page.route((url) => url.pathname === '/api/v1/ai/reviews', async (route) => {
    await route.fulfill({ status: 200, headers: { 'cache-control': 'private, max-age=0' }, json: { data: [candidate], next_cursor: null } })
  })
  let reads = 0
  page.on('request', (request) => { if (new URL(request.url()).pathname === '/api/v1/ai/reviews') reads++ })
  await page.goto('/ai/reviews')
  await expect(page.getByText(quoteExactText(candidate.raw_value))).toBeVisible()
  const initialReads = reads
  await leaveDocument(page, false)
  await returnFromBFCache(page, diagnostics)
  await expect(page.getByRole('heading', { name: text.restoreTitle })).toBeVisible()
  await expect(page.getByText(messages.scan.restoreReady)).toBeVisible()
  await expect(page.getByText(quoteExactText(candidate.raw_value))).toHaveCount(0)
  expect(reads).toBe(initialReads)
  await page.getByRole('button', { name: messages.scan.restoreContinue }).click()
  await expect(page.getByText(quoteExactText(candidate.raw_value))).toBeVisible()
  expect(reads).toBeGreaterThan(initialReads)
  expect(writes).toEqual([])
})
