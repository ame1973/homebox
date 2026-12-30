import { DatabaseSync } from 'node:sqlite'
import type { Page } from '@playwright/test'
import { messages } from '../../src/lib/messages.ts'
import { quoteExactText } from '../../src/lib/text-literal.ts'
import { test, expect } from './auth-fixture.ts'
import { provision, watchDomainWrites } from './domain-helpers.ts'

const { aiJobs: jobs, aiReviews: reviews, catalog } = messages
const name = 'Fixture projector', candidate = 'PendingKeywordFixture', diagnostic = 'PrivateDiagnosticFixture'
const itemID = 'retained-item', reviewID = 'retained-review', source = 'completed-source', failed = 'failed-job'

// Retained synthetic records only. No worker, queue mutation or review decision.
function seed(database: string) {
  const db = new DatabaseSync(database), now = '2026-11-27T00:00:00Z'
  try {
    db.exec('PRAGMA foreign_keys=ON; BEGIN IMMEDIATE')
    db.prepare(`INSERT INTO items(id,name,tracking_mode,status,created_at,updated_at)
      VALUES(?,?,'individual','active',?,?)`).run(itemID, name, now, now)
    const counter = db.prepare('INSERT INTO projection_revisions(entity_type,entity_id,revision) VALUES(?,?,1)')
    counter.run('item', itemID)
    counter.run('search_doc', JSON.stringify(['item', itemID]))
    const item = { id: itemID, name, brand: null, model: null, category_id: null, description: '', notes: '',
      tracking_mode: 'individual', unit_code: 'pcs', base_unit: 'pcs', scale_factor: 1, status: 'active' }
    db.prepare(`INSERT INTO current_projections(entity_type,entity_id,entity_revision,payload_json,updated_at)
      VALUES('item',?,1,?,?)`).run(itemID, JSON.stringify(item), now)
    const job = db.prepare(`INSERT INTO ai_jobs(id,kind,item_id,status,error_message,available_at,created_at,updated_at)
      VALUES(?,'ocr',?,?,?,?,?,?)`)
    job.run(failed, itemID, 'failed', diagnostic, now, now, now)
    job.run(source, itemID, 'completed', null, now, now, now)
    db.prepare(`INSERT INTO ai_review_entries(id,item_id,source_job_id,field_key,raw_value,state,created_at,updated_at)
      VALUES(?,?,?,'keyword',?,'needs_review',?,?)`).run(reviewID, itemID, source, candidate, now, now)
    counter.run('ai_review', reviewID)
    db.exec('COMMIT')
    expect(db.prepare('PRAGMA foreign_key_check').all()).toEqual([])
  } finally { db.close() }
}

test.use({ applicationDatabaseFixture: { prepare: seed }, trace: 'off', screenshot: 'off', video: 'off' })

async function checkStatus(page: Page) {
  const result = page.waitForResponse(reply => new URL(reply.url()).pathname === '/api/v1/ai/jobs')
  await page.goto('/settings/ai-jobs')
  const reply = await result
  expect(reply.status()).toBe(200)
  expect(reply.headers()['cache-control']).toBe('no-store')
  const body = await reply.json()
  expect(body.data).toHaveLength(2)
  expect(JSON.stringify(body)).not.toContain(diagnostic)
  expect(JSON.stringify(body)).not.toContain(candidate)
  await expect(page.getByText(quoteExactText(source), { exact: true })).toBeVisible()
  await page.getByRole('combobox', { name: jobs.filter }).selectOption('failed')
  await expect(page.getByText(quoteExactText(failed), { exact: true })).toBeVisible()
  await expect(page.getByText(quoteExactText(source), { exact: true })).toHaveCount(0)
  await expect(page.getByText(jobs.errorRecorded)).toBeVisible()
  await expect(page.locator('body')).not.toContainText(diagnostic)
  expect(new URL(page.url()).search).toBe('')
}

async function inspectPending(page: Page) {
  await page.goto('/ai/reviews')
  await expect(page.getByRole('heading', { name: reviews.states.needs_review, level: 2, exact: true })).toBeVisible()
  await page.getByRole('button', { name: `${reviews.inspect} ${quoteExactText(reviewID)}` }).click()
  const region = page.getByRole('region', { name: reviews.inspectionTitle })
  for (const value of [name, source, candidate]) await expect(region.getByText(quoteExactText(value), { exact: true })).toBeVisible()
  await expect(page.locator('body')).not.toContainText(diagnostic)
  expect(new URL(page.url()).search).toBe('')
}

async function checkCatalog(page: Page) {
  await page.goto('/items')
  const search = page.getByRole('searchbox', { name: catalog.search, exact: true })
  for (const term of [candidate, 'projector']) {
    await search.fill(term)
    const result = page.waitForResponse(reply => {
      const url = new URL(reply.url())
      return url.pathname === '/api/v1/items' && url.searchParams.get('q') === term
    })
    await page.getByRole('button', { name: catalog.apply, exact: true }).click()
    const reply = await result
    expect(reply.status()).toBe(200)
    const body = await reply.json()
    expect(body.next_cursor).toBeNull()
    expect(JSON.stringify(body)).not.toContain(candidate)
    if (term === candidate) {
      expect(body.data).toEqual([])
      await expect(page.getByText(catalog.empty, { exact: true })).toBeVisible()
    } else {
      expect(body.data).toEqual([expect.objectContaining({ id: itemID, name, revision: 1 })])
      await expect(page.getByText(name, { exact: true })).toBeVisible()
    }
  }
}

test('keeps retained diagnostics private and pending keywords out of catalog results across restart', async ({ page, application }) => {
  await provision(page, application)
  const writes = watchDomainWrites(page, ['/api/v1/ai/', '/api/v1/items'])
  await checkStatus(page)
  await inspectPending(page)
  await checkCatalog(page)
  await page.goto('about:blank')
  await application.restart()
  await checkCatalog(page)
  await checkStatus(page)
  await inspectPending(page)
  expect(writes).toHaveLength(0)
})
