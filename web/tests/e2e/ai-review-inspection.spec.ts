import AxeBuilder from '@axe-core/playwright'
import { DatabaseSync } from 'node:sqlite'
import { messages } from '../../src/lib/messages.ts'
import { quoteExactText } from '../../src/lib/text-literal.ts'
import { test, expect } from './auth-fixture.ts'
import { noOverflow, provision, watchDomainWrites, writeContext } from './domain-helpers.ts'

const text = messages.aiReviews
const itemID = 'item/家\0', reviewID = 'review/家\0', raw = 'Private review candidate'
const item = { id: itemID, revision: 5, name: 'Actual review Item', brand: 'Actual brand', model: null, category_id: null,
  description: 'Actual Item description', notes: '', tracking_mode: 'individual', unit_code: 'pcs', base_unit: 'pcs', scale_factor: 1, status: 'active' }

function seedReviewFixture(database: string) {
  const db = new DatabaseSync(database), now = '2026-11-27T00:00:00Z'
  try {
    db.exec('PRAGMA foreign_keys=ON; BEGIN IMMEDIATE')
    db.prepare(`INSERT INTO items(id,name,brand,tracking_mode,status,description,created_at,updated_at)
      VALUES(?,?,?,?,?,?,?,?)`).run(itemID, item.name, item.brand, item.tracking_mode, item.status, item.description, now, now)
    const counter = db.prepare('INSERT INTO projection_revisions(entity_type,entity_id,revision) VALUES(?,?,?)')
    counter.run('item', itemID, item.revision)
    counter.run('search_doc', JSON.stringify(['item', itemID]), 1)
    const { revision: _revision, ...projection } = item
    db.prepare('INSERT INTO current_projections(entity_type,entity_id,entity_revision,payload_json,updated_at) VALUES(?,?,?,?,?)')
      .run('item', itemID, item.revision, JSON.stringify(projection), now)
    db.prepare(`INSERT INTO ai_review_entries(id,item_id,field_key,raw_value,state,created_at,updated_at)
      VALUES(?,?,?,?,?,?,?)`).run(reviewID, itemID, 'keyword', raw, 'needs_review', now, now)
    counter.run('ai_review', reviewID, 7)
    db.exec('COMMIT')
    expect(db.prepare('PRAGMA foreign_key_check').all()).toEqual([])
  } finally { db.close() }
}

test.use({ trace: 'off', screenshot: 'off', video: 'off', applicationDatabaseFixture: { prepare: seedReviewFixture } })

test('inspects retained Item and review through actual authenticated reads without a decision', async ({ page, application }) => {
  await provision(page, application)
  const requests: URL[] = [], writes = watchDomainWrites(page, ['/api/v1/ai/reviews', '/api/v1/items'])
  page.on('request', (request) => {
    const url = new URL(request.url())
    if (url.pathname === '/api/v1/ai/reviews' || url.pathname === '/api/v1/items-by-identity') requests.push(url)
  })
  await page.goto('/ai/reviews')
  await expect(page.getByText(quoteExactText(raw))).toBeVisible()
  await page.getByRole('button', { name: `${text.inspect} ${quoteExactText(reviewID)}` }).click()
  const region = page.getByRole('region', { name: text.inspectionTitle })
  await expect(region.getByRole('heading', { name: text.inspectionTitle, level: 2 })).toBeFocused()
  await expect(region.getByText(quoteExactText(item.name))).toBeVisible()
  await expect(region.getByText(quoteExactText(item.description))).toBeVisible()
  await expect(region.getByText(quoteExactText(raw))).toBeVisible()
  await expect(region.getByText(text.inspectionChanged)).toHaveCount(0)
  const itemReads = requests.filter((url) => url.pathname === '/api/v1/items-by-identity')
  expect(itemReads).toHaveLength(2)
  expect(itemReads.every((url) => url.searchParams.get('id') === itemID)).toBe(true)
  expect(requests.some((url) => url.pathname === '/api/v1/ai/reviews' && url.searchParams.get('item_id') === itemID)).toBe(true)
  expect(new URL(page.url()).pathname).toBe('/ai/reviews')
  expect(new URL(page.url()).search).toBe('')
  expect(writes).toEqual([])
  await noOverflow(page)
  expect((await new AxeBuilder({ page }).withTags(['wcag2a', 'wcag2aa', 'wcag21aa', 'wcag22aa']).analyze()).violations).toEqual([])
  await region.getByRole('button', { name: text.closeInspection }).click()
  await expect(region).toHaveCount(0)
  await expect(page.getByRole('button', { name: `${text.inspect} ${quoteExactText(reviewID)}` })).toBeFocused()
  expect(writes).toEqual([])
})


test('warns when another authenticated decision changes the displayed candidate before inspection', async ({ page, application }) => {
  await provision(page, application)
  await page.goto('/ai/reviews')
  await expect(page.getByText(quoteExactText(raw))).toBeVisible()
  const endpoint = new URL('/api/v1/ai/reviews-by-identity', application.url)
  endpoint.searchParams.set('id', reviewID)
  const changed = await page.request.patch(endpoint.href, { headers: await writeContext(page, application.url, 7),
    data: { action: 'correct', corrected_value: 'Reviewed elsewhere', item_revision: item.revision } })
  expect(changed.status()).toBe(200)
  const writes = watchDomainWrites(page, ['/api/v1/ai/reviews', '/api/v1/items'])
  await page.getByRole('button', { name: `${text.inspect} ${quoteExactText(reviewID)}` }).click()
  const region = page.getByRole('region', { name: text.inspectionTitle })
  await expect(region.getByText(text.inspectionChanged)).toBeVisible()
  await expect(region.getByText(quoteExactText('Reviewed elsewhere')).first()).toBeVisible()
  await expect(region.getByRole('heading', { name: text.states.corrected, level: 4 })).toBeVisible()
  expect(writes).toEqual([])
})
