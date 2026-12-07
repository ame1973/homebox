import { beforeEach, expect, it, vi } from 'vitest'
import { ApiError } from '@/lib/api/client'
import * as catalog from '@/lib/api/catalog'
import * as links from '@/lib/api/catalog-links'
import * as taxonomy from '@/lib/api/taxonomy'
import type { Category, Tag } from '@/lib/api/taxonomy'
import * as model from './model'
import { freezeReviewCommand } from './commands'
import { classificationChoice, classificationDecision, readReviewClassification, sameClassificationChoice } from './classification'

vi.mock('@/lib/api/catalog', async (original) => ({ ...await original<typeof import('@/lib/api/catalog')>(), fetchItemByIdentity: vi.fn() }))
vi.mock('@/lib/api/catalog-links', async (original) => ({ ...await original<typeof import('@/lib/api/catalog-links')>(), fetchItemTagsPageByIdentity: vi.fn() }))
vi.mock('@/lib/api/taxonomy', async (original) => ({ ...await original<typeof import('@/lib/api/taxonomy')>(), fetchCategoriesPage: vi.fn(), fetchTagsPage: vi.fn() }))
vi.mock('./model', async (original) => ({ ...await original<typeof import('./model')>(), readReviewContext: vi.fn() }))

const item = { id: 'legacy/item\0😀', revision: 3, name: 'Actual Item', brand: null, model: null, category_id: 'old', description: '', notes: '',
  tracking_mode: 'individual', unit_code: 'pcs', base_unit: 'pcs', scale_factor: 1, status: 'active' } as const
const review = { id: 'review', revision: 7, item_id: item.id, field_key: 'category', raw_value: 'private candidate',
  corrected_value: null, state: 'needs_review', media_id: null, source_job_id: null, effective_value: null,
  confidence: null, model_id: null, reviewed_at: null } as const
const scope = { itemID: item.id, reviewID: review.id }
const category = (id: string, parent_id: string | null = null, name = id, revision = 1): Category => ({ id, parent_id, name, revision })
const tag = (id: string, name = id, revision = 1): Tag => ({ id, name, revision })
const categories = [category('root', null, ' Root ', 2), category('old', 'root', 'Same', 4), category('new\0/家', 'root', 'Same', 6)]
const assigned = [tag('assigned', ' Assigned\0 ', 5)]
const available = [...assigned, tag('target\0/家', ' Target\r\né ', 8)]
const signal = () => new AbortController().signal

beforeEach(() => {
  vi.resetAllMocks()
  vi.mocked(model.readReviewContext).mockResolvedValue({ item, review })
  vi.mocked(catalog.fetchItemByIdentity).mockResolvedValue(item)
  vi.mocked(taxonomy.fetchCategoriesPage).mockResolvedValue({ data: categories.map((row) => ({ ...row })), next_cursor: null })
  vi.mocked(taxonomy.fetchTagsPage).mockResolvedValue({ data: available, next_cursor: null })
  vi.mocked(links.fetchItemTagsPageByIdentity).mockResolvedValue({ data: assigned, next_cursor: null })
})

it('brackets the complete actual Category graph with the selected Item and derives explicit leaf-to-root paths', async () => {
  const abort = signal(), source = await readReviewClassification(scope, abort)
  expect(source.kind).toBe('category')
  expect(model.readReviewContext).toHaveBeenCalledExactlyOnceWith(scope, abort)
  expect(taxonomy.fetchCategoriesPage).toHaveBeenCalledExactlyOnceWith({ limit: 100 }, abort)
  expect(links.fetchItemTagsPageByIdentity).not.toHaveBeenCalled(); expect(taxonomy.fetchTagsPage).not.toHaveBeenCalled()
  expect(catalog.fetchItemByIdentity).toHaveBeenCalledExactlyOnceWith(item.id, abort)
  expect(vi.mocked(model.readReviewContext).mock.invocationCallOrder[0]).toBeLessThan(vi.mocked(taxonomy.fetchCategoriesPage).mock.invocationCallOrder[0]!)
  expect(vi.mocked(taxonomy.fetchCategoriesPage).mock.invocationCallOrder[0]).toBeLessThan(vi.mocked(catalog.fetchItemByIdentity).mock.invocationCallOrder[0]!)
  const choice = classificationChoice(source, 'new\0/家')
  expect(choice).toEqual({ kind: 'category', source: { item, review }, currentPath: [{ id: 'old', name: 'Same', revision: 4 }, { id: 'root', name: ' Root ', revision: 2 }],
    targetPath: [{ id: 'new\0/家', name: 'Same', revision: 6 }, { id: 'root', name: ' Root ', revision: 2 }] })
  expect(classificationDecision(choice, 'accept')).toEqual({ action: 'accept', category_path: choice.kind === 'category' ? choice.targetPath : [] })
  expect(classificationDecision(choice, 'correct')).toEqual({ action: 'correct', corrected_value: 'Same', category_path: choice.kind === 'category' ? choice.targetPath : [] })
  expect(() => classificationChoice(source, 'private candidate')).toThrowError(expect.objectContaining({ code: 'NOT_FOUND' }))
})

it('reads all assigned Tag pages and the actual available index for the exact Item identity', async () => {
  const tagReview = { ...review, field_key: 'tag' }
  vi.mocked(model.readReviewContext).mockResolvedValue({ item, review: tagReview })
  const rows = Array.from({ length: 205 }, (_, i) => tag(`tag-${i}`, `Tag ${i}`, i + 1))
  vi.mocked(links.fetchItemTagsPageByIdentity).mockResolvedValueOnce({ data: rows.slice(0, 100), next_cursor: 'first' })
    .mockResolvedValueOnce({ data: rows.slice(100, 200), next_cursor: 'second' }).mockResolvedValueOnce({ data: rows.slice(200), next_cursor: null })
  vi.mocked(taxonomy.fetchTagsPage).mockResolvedValueOnce({ data: rows.slice(0, 100), next_cursor: 'available-first' })
    .mockResolvedValueOnce({ data: rows.slice(100, 200), next_cursor: 'available-second' }).mockResolvedValueOnce({ data: [...rows.slice(200), available[1]!], next_cursor: null })
  const abort = signal(), source = await readReviewClassification(scope, abort)
  expect(source.kind).toBe('tag')
  if (source.kind !== 'tag') throw new Error('expected Tag source')
  expect(source.assigned).toEqual(rows)
  expect(links.fetchItemTagsPageByIdentity).toHaveBeenNthCalledWith(3, item.id, { limit: 100, cursor: 'second' }, abort)
  expect(taxonomy.fetchTagsPage).toHaveBeenNthCalledWith(3, { limit: 100, cursor: 'available-second' }, abort)
  expect(taxonomy.fetchCategoriesPage).not.toHaveBeenCalled()
  expect(catalog.fetchItemByIdentity).toHaveBeenCalledExactlyOnceWith(item.id, abort)
  const existing = classificationChoice(source, 'tag-101')
  expect(existing).toMatchObject({ kind: 'tag', target: rows[101], alreadyAssigned: true, canApply: true })
  expect(classificationDecision(existing, 'correct')).toEqual({ action: 'correct', corrected_value: rows[101]!.name, tag_target: rows[101] })
  const newTag = classificationChoice(source, 'target\0/家')
  expect(newTag).toMatchObject({ kind: 'tag', target: available[1], alreadyAssigned: false, canApply: false })
  expect(() => classificationDecision(newTag, 'accept')).toThrowError(expect.objectContaining({ code: 'VALIDATION_ERROR' }))
})

it.each([99, 100, 105])('honors the 100-member write limit without truncating an existing %i-member set', async (count) => {
  const tagReview = { ...review, field_key: 'tag' }
  vi.mocked(model.readReviewContext).mockResolvedValue({ item, review: tagReview })
  const rows = Array.from({ length: count }, (_, i) => tag(`tag-${i}`, `Tag ${i}`))
  vi.mocked(links.fetchItemTagsPageByIdentity).mockResolvedValueOnce({ data: rows.slice(0, 100), next_cursor: count > 100 ? 'next' : null })
  if (count > 100) vi.mocked(links.fetchItemTagsPageByIdentity).mockResolvedValueOnce({ data: rows.slice(100), next_cursor: null })
  vi.mocked(taxonomy.fetchTagsPage).mockResolvedValueOnce({ data: [...rows, available[1]!].slice(0, 100), next_cursor: count >= 100 ? 'next' : null })
  if (count >= 100) vi.mocked(taxonomy.fetchTagsPage).mockResolvedValueOnce({ data: [...rows, available[1]!].slice(100), next_cursor: null })
  const source = await readReviewClassification(scope, signal())
  const existing = classificationChoice(source, 'tag-0'), proposed = classificationChoice(source, 'target\0/家')
  expect(existing).toMatchObject({ kind: 'tag', alreadyAssigned: true, canApply: true, assigned: rows })
  expect(proposed).toMatchObject({ kind: 'tag', alreadyAssigned: false, canApply: count < 100, assigned: rows })
  if (count < 100) expect(classificationDecision(proposed, 'accept')).toEqual({ action: 'accept', tag_target: available[1] })
  else expect(() => classificationDecision(proposed, 'accept')).toThrowError(expect.objectContaining({ code: 'VALIDATION_ERROR' }))
})

it('compares exact reviewed paths, selected targets and complete memberships rather than labels alone', async () => {
  const categorySource = await readReviewClassification(scope, signal()), original = classificationChoice(categorySource, 'new\0/家')
  expect(sameClassificationChoice(original, classificationChoice(categorySource, 'new\0/家'))).toBe(true)
  expect(sameClassificationChoice(original, classificationChoice(categorySource, 'old'))).toBe(false)
  expect(sameClassificationChoice(original, { ...original, source: { item: { ...item, revision: 4 }, review } })).toBe(false)
  expect(sameClassificationChoice(original, { ...original, source: { item, review: { ...review, raw_value: 'Changed' } } })).toBe(false)
  vi.mocked(taxonomy.fetchCategoriesPage).mockResolvedValueOnce({ data: categories.map((row) => row.id === 'root' ? { ...row, name: 'Changed' } : row), next_cursor: null })
  const changed = await readReviewClassification(scope, signal())
  expect(sameClassificationChoice(original, classificationChoice(changed, 'new\0/家'))).toBe(false)
  vi.mocked(model.readReviewContext).mockResolvedValue({ item, review: { ...review, field_key: 'tag' } })
  const tagSource = await readReviewClassification(scope, signal()), first = classificationChoice(tagSource, 'target\0/家')
  expect(sameClassificationChoice(first, classificationChoice(tagSource, 'target\0/家'))).toBe(true)
  expect(sameClassificationChoice(original, first)).toBe(false)
  vi.mocked(taxonomy.fetchTagsPage).mockResolvedValueOnce({ data: [...assigned, { ...available[1]!, revision: 9 }], next_cursor: null })
  const newer = await readReviewClassification(scope, signal())
  expect(sameClassificationChoice(first, classificationChoice(newer, 'target\0/家'))).toBe(false)
  expect(sameClassificationChoice(undefined, undefined)).toBe(true); expect(sameClassificationChoice(first, undefined)).toBe(false)
})

it('compares Tag membership as an exact set and detects another membership changing', async () => {
  const tagReview = { ...review, field_key: 'tag' }
  vi.mocked(model.readReviewContext).mockResolvedValue({ item, review: tagReview })
  const initial = [tag('a', ' A ', 1), tag('b', ' B ', 2)], target = tag('__proto__', 'Distinct', 3)
  vi.mocked(links.fetchItemTagsPageByIdentity).mockResolvedValueOnce({ data: initial, next_cursor: null })
  vi.mocked(taxonomy.fetchTagsPage).mockResolvedValueOnce({ data: [...initial, target], next_cursor: null })
  const source = await readReviewClassification(scope, signal()), choice = classificationChoice(source, '__proto__')
  vi.mocked(links.fetchItemTagsPageByIdentity).mockResolvedValueOnce({ data: [...initial].reverse(), next_cursor: null })
  vi.mocked(taxonomy.fetchTagsPage).mockResolvedValueOnce({ data: [...initial, target], next_cursor: null })
  const reordered = await readReviewClassification(scope, signal())
  expect(sameClassificationChoice(choice, classificationChoice(reordered, '__proto__'))).toBe(true)
  if (choice.kind !== 'tag') throw new Error('expected Tag choice')
  const duplicate = { ...choice, assigned: [initial[0]!, initial[0]!] }
  expect(sameClassificationChoice(duplicate, choice)).toBe(false)
  expect(sameClassificationChoice(choice, duplicate)).toBe(false)
  const replacement = [initial[0]!, tag('c', ' B ', 2)]
  vi.mocked(links.fetchItemTagsPageByIdentity).mockResolvedValueOnce({ data: replacement, next_cursor: null })
  vi.mocked(taxonomy.fetchTagsPage).mockResolvedValueOnce({ data: [...replacement, target], next_cursor: null })
  const changed = await readReviewClassification(scope, signal())
  expect(sameClassificationChoice(choice, classificationChoice(changed, '__proto__'))).toBe(false)
})

it('rejects inconsistent selected Tag or action data before preparing a decision', async () => {
  vi.mocked(model.readReviewContext).mockResolvedValue({ item, review: { ...review, field_key: 'tag' } })
  const source = await readReviewClassification(scope, signal()), choice = classificationChoice(source, 'assigned')
  if (choice.kind !== 'tag') throw new Error('expected Tag choice')
  expect(classificationDecision(choice, 'accept')).toEqual({ action: 'accept', tag_target: assigned[0] })
  expect(() => classificationDecision({ ...choice, target: { ...choice.target, revision: 99 } }, 'accept')).toThrowError(expect.objectContaining({ code: 'VALIDATION_ERROR' }))
  expect(() => classificationDecision(choice, 'reject' as never)).toThrowError(expect.objectContaining({ code: 'VALIDATION_ERROR' }))
  expect(() => classificationChoice({ ...source, kind: 'tag', source: { item, review } } as never, 'assigned')).toThrowError(expect.objectContaining({ code: 'VALIDATION_ERROR' }))
})

it('snapshots exact selected proofs and corrections independently of later caller mutation', async () => {
  const caller = { item: { ...item, name: String(item.name) }, review: { ...review } }
  vi.mocked(model.readReviewContext).mockResolvedValueOnce(caller)
  const source = await readReviewClassification(scope, signal()), choice = classificationChoice(source, 'new\0/家')
  const decision = classificationDecision(choice, 'correct')
  const command = freezeReviewCommand({ source: choice.source, decision })
  if (source.kind !== 'category' || choice.kind !== 'category' || decision.action !== 'correct' || !decision.category_path) throw new Error('expected Category correction')
  caller.item.name = 'Changed after selection'
  expect(choice.source.item.name).toBe('Actual Item')
  ;(source.categories.byID.get('new\0/家') as { name: string }).name = 'Changed in memory'
  expect(choice.targetPath[0]?.name).toBe('Same')
  ;(choice.targetPath[0] as { name: string }).name = 'Changed after preparing decision'
  ;(choice.source.item as { name: string }).name = 'Changed after freezing'
  expect(decision.corrected_value).toBe('Same'); expect(decision.category_path[0]?.name).toBe('Same')
  expect(command.source.item.name).toBe('Actual Item')
  expect(command.decision).toEqual({ action: 'correct', corrected_value: 'Same', category_path: [{ id: 'new\0/家', name: 'Same', revision: 6 }, { id: 'root', name: ' Root ', revision: 2 }] })
  expect(Object.isFrozen(command.source.item)).toBe(true); expect(Object.isFrozen(command.decision.category_path)).toBe(true)
})

it('rejects changed Item snapshots, missing current Categories, invalid graphs and nonclassification candidates', async () => {
  vi.mocked(catalog.fetchItemByIdentity).mockResolvedValueOnce({ ...item, name: 'Changed without revision' })
  await expect(readReviewClassification(scope, signal())).rejects.toMatchObject({ code: 'INVALID_RESPONSE' })
  vi.mocked(taxonomy.fetchCategoriesPage).mockResolvedValueOnce({ data: [categories[0]!], next_cursor: null })
  await expect(readReviewClassification(scope, signal())).rejects.toMatchObject({ code: 'INVALID_RESPONSE' })
  vi.mocked(taxonomy.fetchCategoriesPage).mockResolvedValueOnce({ data: [category('a', 'b'), category('b', 'a')], next_cursor: null })
  await expect(readReviewClassification(scope, signal())).rejects.toMatchObject({ code: 'INVALID_RESPONSE' })
  vi.mocked(model.readReviewContext).mockResolvedValueOnce({ item, review: { ...review, field_key: 'keyword' } })
  await expect(readReviewClassification(scope, signal())).rejects.toMatchObject({ code: 'VALIDATION_ERROR' })
})

it('rejects inconsistent assigned versus available Tag authority and never treats a failed page as empty', async () => {
  vi.mocked(model.readReviewContext).mockResolvedValue({ item, review: { ...review, field_key: 'tag' } })
  for (const rows of [[], [{ ...assigned[0]!, name: 'Changed' }], [{ ...assigned[0]!, revision: 6 }]]) {
    vi.mocked(taxonomy.fetchTagsPage).mockResolvedValueOnce({ data: rows, next_cursor: null })
    await expect(readReviewClassification(scope, signal())).rejects.toMatchObject({ code: 'INVALID_RESPONSE' })
  }
  vi.mocked(links.fetchItemTagsPageByIdentity).mockResolvedValueOnce({ data: [assigned[0]!], next_cursor: 'next' }).mockRejectedValueOnce(new ApiError('NETWORK_ERROR'))
  await expect(readReviewClassification(scope, signal())).rejects.toMatchObject({ code: 'NETWORK_ERROR' })
})

it('rejects cross-page duplicates and cursor cycles for assigned and available sources', async () => {
  vi.mocked(model.readReviewContext).mockResolvedValue({ item, review: { ...review, field_key: 'tag' } })
  vi.mocked(links.fetchItemTagsPageByIdentity).mockResolvedValueOnce({ data: assigned, next_cursor: 'next' }).mockResolvedValueOnce({ data: assigned, next_cursor: null })
  await expect(readReviewClassification(scope, signal())).rejects.toMatchObject({ code: 'INVALID_RESPONSE' })
  vi.mocked(links.fetchItemTagsPageByIdentity).mockResolvedValueOnce({ data: [], next_cursor: 'loop' }).mockResolvedValueOnce({ data: [], next_cursor: 'loop' })
  await expect(readReviewClassification(scope, signal())).rejects.toMatchObject({ code: 'INVALID_RESPONSE' })
  vi.mocked(taxonomy.fetchTagsPage).mockResolvedValueOnce({ data: available, next_cursor: 'next' }).mockResolvedValueOnce({ data: [available[1]!], next_cursor: null })
  await expect(readReviewClassification(scope, signal())).rejects.toMatchObject({ code: 'INVALID_RESPONSE' })
})

it('retains empty current Category paths and rejects missing selections, oversized paths or wrong kinds', async () => {
  const unclassified = { ...item, category_id: null }
  vi.mocked(model.readReviewContext).mockResolvedValue({ item: unclassified, review })
  vi.mocked(catalog.fetchItemByIdentity).mockResolvedValue(unclassified)
  const source = await readReviewClassification(scope, signal()), choice = classificationChoice(source, 'old')
  expect(choice).toMatchObject({ kind: 'category', currentPath: [] })
  expect(() => classificationChoice(source, '')).toThrowError(expect.objectContaining({ code: 'VALIDATION_ERROR' }))
  expect(() => classificationChoice(source, 'missing')).toThrowError(expect.objectContaining({ code: 'NOT_FOUND' }))
  expect(() => classificationDecision({ ...choice, source: { item: unclassified, review: { ...review, field_key: 'tag' } } }, 'accept')).toThrowError(expect.objectContaining({ code: 'VALIDATION_ERROR' }))
  const path = Array.from({ length: 1025 }, (_, i) => category(`node-${i}`, i === 0 ? null : `node-${i - 1}`))
  for (let i = 0; i < path.length; i += 100) vi.mocked(taxonomy.fetchCategoriesPage).mockResolvedValueOnce({ data: path.slice(i, i + 100), next_cursor: i + 100 < path.length ? `next-${i}` : null })
  const deep = await readReviewClassification(scope, signal()), deepChoice = classificationChoice(deep, 'node-1024')
  expect(deepChoice.kind === 'category' && deepChoice.targetPath).toHaveLength(1025)
  expect(() => classificationDecision(deepChoice, 'accept')).toThrowError(expect.objectContaining({ code: 'VALIDATION_ERROR' }))
})

it('enforces the serialized 128-KiB body budget separately from the Category depth limit', async () => {
  const unclassified = { ...item, category_id: null }
  vi.mocked(model.readReviewContext).mockResolvedValue({ item: unclassified, review })
  vi.mocked(catalog.fetchItemByIdentity).mockResolvedValue(unclassified)
  const rows = Array.from({ length: 120 }, (_, i) => category(`node-${i}`, i === 0 ? null : `node-${i - 1}`, '\0'.repeat(200)))
  vi.mocked(taxonomy.fetchCategoriesPage).mockResolvedValueOnce({ data: rows.slice(0, 100), next_cursor: 'next' }).mockResolvedValueOnce({ data: rows.slice(100), next_cursor: null })
  const source = await readReviewClassification(scope, signal()), choice = classificationChoice(source, 'node-119')
  expect(choice.kind === 'category' && choice.targetPath).toHaveLength(120)
  expect(() => classificationDecision(choice, 'accept')).toThrowError(expect.objectContaining({ code: 'VALIDATION_ERROR' }))
  expect(() => classificationDecision(choice, 'correct')).toThrowError(expect.objectContaining({ code: 'VALIDATION_ERROR' }))
})

it('does not proceed to unrelated reads after an assigned-membership failure or cancellation', async () => {
  vi.mocked(model.readReviewContext).mockResolvedValue({ item, review: { ...review, field_key: 'tag' } })
  vi.mocked(links.fetchItemTagsPageByIdentity).mockRejectedValueOnce(new ApiError('NETWORK_ERROR'))
  await expect(readReviewClassification(scope, signal())).rejects.toMatchObject({ code: 'NETWORK_ERROR' })
  expect(taxonomy.fetchTagsPage).not.toHaveBeenCalled(); expect(catalog.fetchItemByIdentity).not.toHaveBeenCalled()
  const active = new AbortController()
  vi.mocked(links.fetchItemTagsPageByIdentity).mockImplementationOnce(async () => { active.abort(); return { data: assigned, next_cursor: null } })
  await expect(readReviewClassification(scope, active.signal)).rejects.toMatchObject({ code: 'REQUEST_ABORTED' })
  expect(taxonomy.fetchTagsPage).not.toHaveBeenCalled(); expect(catalog.fetchItemByIdentity).not.toHaveBeenCalled()
})

it('honors cancellation and discards a changed or canceled final Item read', async () => {
  const abort = new AbortController(); abort.abort()
  await expect(readReviewClassification(scope, abort.signal)).rejects.toMatchObject({ code: 'REQUEST_ABORTED' })
  expect(model.readReviewContext).not.toHaveBeenCalled()
  const active = new AbortController()
  vi.mocked(catalog.fetchItemByIdentity).mockImplementationOnce(async () => { active.abort(); return item })
  await expect(readReviewClassification(scope, active.signal)).rejects.toMatchObject({ code: 'REQUEST_ABORTED' })
})
