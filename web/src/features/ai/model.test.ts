import { beforeEach, expect, it, vi } from 'vitest'
import { ApiError } from '@/lib/api/client'
import * as catalog from '@/lib/api/catalog'
import * as api from '@/lib/api/reviews'
import { readReviewContext, reviewedReviewContext, sameReviewContext } from './model'

vi.mock('@/lib/api/catalog', async (original) => ({ ...await original<typeof import('@/lib/api/catalog')>(), fetchItemByIdentity: vi.fn() }))
vi.mock('@/lib/api/reviews', async (original) => ({ ...await original<typeof import('@/lib/api/reviews')>(), fetchReviewPage: vi.fn() }))

const item = { id: 'item/家\0', revision: 3, name: 'Actual Item', brand: null, model: null, category_id: null, description: '', notes: '',
  tracking_mode: 'individual', unit_code: 'pcs', base_unit: 'pcs', scale_factor: 1, status: 'active' } as const
const review = { id: 'review', revision: 7, item_id: item.id, field_key: 'keyword', raw_value: 'PrivateCandidate',
  corrected_value: null, state: 'needs_review', media_id: null, source_job_id: null, effective_value: null,
  confidence: null, model_id: null, reviewed_at: null } as const
const signal = () => new AbortController().signal
const scope = { itemID: item.id, reviewID: review.id }

beforeEach(() => {
  vi.resetAllMocks()
  vi.mocked(catalog.fetchItemByIdentity).mockResolvedValue(item)
  vi.mocked(api.fetchReviewPage).mockResolvedValue({ data: [review], next_cursor: null })
})

it('reads the selected actual Item and complete review scope between matching Item snapshots', async () => {
  const abort = signal(), result = await readReviewContext(scope, abort)
  expect(result).toEqual({ item, review })
  expect(catalog.fetchItemByIdentity).toHaveBeenCalledTimes(2)
  expect(catalog.fetchItemByIdentity).toHaveBeenNthCalledWith(1, item.id, abort)
  expect(catalog.fetchItemByIdentity).toHaveBeenNthCalledWith(2, item.id, abort)
  expect(api.fetchReviewPage).toHaveBeenCalledExactlyOnceWith({ item_id: item.id, limit: 100 }, abort)
  expect(vi.mocked(catalog.fetchItemByIdentity).mock.invocationCallOrder[0]).toBeLessThan(vi.mocked(api.fetchReviewPage).mock.invocationCallOrder[0]!)
  expect(vi.mocked(api.fetchReviewPage).mock.invocationCallOrder[0]).toBeLessThan(vi.mocked(catalog.fetchItemByIdentity).mock.invocationCallOrder[1]!)
})

it('completes all Item pages, retains exact identities and never treats a prefix as complete', async () => {
  const rows = Array.from({ length: 205 }, (_, index) => ({ ...review, id: `candidate-${index}` }))
  vi.mocked(api.fetchReviewPage).mockResolvedValueOnce({ data: rows.slice(0, 100), next_cursor: 'first' })
    .mockResolvedValueOnce({ data: rows.slice(100, 200), next_cursor: 'second' })
    .mockResolvedValueOnce({ data: [...rows.slice(200), review], next_cursor: null })
  expect(await readReviewContext(scope, signal())).toEqual({ item, review })
  expect(api.fetchReviewPage).toHaveBeenNthCalledWith(3, { item_id: item.id, limit: 100, cursor: 'second' }, expect.any(AbortSignal))
})

it('rejects changed Item snapshots, incorrect candidate scope, duplicates and continuation cycles', async () => {
  vi.mocked(catalog.fetchItemByIdentity).mockResolvedValueOnce(item).mockResolvedValueOnce({ ...item, name: 'Changed without revision' })
  await expect(readReviewContext(scope, signal())).rejects.toMatchObject({ code: 'INVALID_RESPONSE' })
  vi.mocked(catalog.fetchItemByIdentity).mockResolvedValue(item)
  vi.mocked(api.fetchReviewPage).mockResolvedValueOnce({ data: [{ ...review, item_id: 'other' }], next_cursor: null })
  await expect(readReviewContext(scope, signal())).rejects.toMatchObject({ code: 'INVALID_RESPONSE' })
  vi.mocked(api.fetchReviewPage).mockResolvedValueOnce({ data: [review], next_cursor: 'next' }).mockResolvedValueOnce({ data: [review], next_cursor: null })
  await expect(readReviewContext(scope, signal())).rejects.toMatchObject({ code: 'INVALID_RESPONSE' })
  vi.mocked(api.fetchReviewPage).mockResolvedValueOnce({ data: [], next_cursor: 'loop' }).mockResolvedValueOnce({ data: [], next_cursor: 'loop' })
  await expect(readReviewContext(scope, signal())).rejects.toMatchObject({ code: 'INVALID_RESPONSE' })
})

it('does not reinterpret a failed or absent selected review as an empty success', async () => {
  vi.mocked(api.fetchReviewPage).mockRejectedValueOnce(new ApiError('NETWORK_ERROR'))
  await expect(readReviewContext(scope, signal())).rejects.toMatchObject({ code: 'NETWORK_ERROR' })
  vi.mocked(api.fetchReviewPage).mockResolvedValueOnce({ data: [], next_cursor: null })
  await expect(readReviewContext(scope, signal())).rejects.toMatchObject({ code: 'NOT_FOUND' })
})

it('snapshots scope before asynchronous reads and honors cancellation', async () => {
  let release: ((value: typeof item) => void) | undefined
  vi.mocked(catalog.fetchItemByIdentity).mockImplementationOnce(() => new Promise((resolve) => { release = resolve }))
  const requested: { itemID: string; reviewID: string } = { ...scope }
  const abort = new AbortController(), result = readReviewContext(requested, abort.signal)
  requested.itemID = 'changed'; requested.reviewID = 'changed'
  release?.(item)
  expect(await result).toEqual({ item, review })
  expect(api.fetchReviewPage).toHaveBeenCalledWith({ item_id: item.id, limit: 100 }, abort.signal)
  abort.abort()
  await expect(readReviewContext(scope, abort.signal)).rejects.toMatchObject({ code: 'REQUEST_ABORTED' })
})

it('withholds invalid selected source and an abort during the final Item read', async () => {
  vi.mocked(api.fetchReviewPage).mockResolvedValueOnce({ data: [{ ...review, raw_value: '\ud800' }], next_cursor: null })
  await expect(readReviewContext(scope, signal())).rejects.toMatchObject({ code: 'INVALID_RESPONSE' })
  const abort = new AbortController()
  vi.mocked(catalog.fetchItemByIdentity).mockResolvedValueOnce(item).mockImplementationOnce(async () => { abort.abort(); return item })
  await expect(readReviewContext(scope, abort.signal)).rejects.toMatchObject({ code: 'REQUEST_ABORTED' })
})

it('validates whole review context and compares values independently of key order', () => {
  const source = reviewedReviewContext({ item, review })
  const reversed = { item: Object.fromEntries(Object.entries(item).reverse()), review: Object.fromEntries(Object.entries(review).reverse()) }
  expect(sameReviewContext(source, reviewedReviewContext(reversed))).toBe(true)
  expect(sameReviewContext(source, { item: { ...item, revision: 4 }, review })).toBe(false)
  expect(sameReviewContext(source, { item, review: { ...review, raw_value: 'Changed' } })).toBe(false)
  expect(sameReviewContext(undefined, undefined)).toBe(true)
  expect(sameReviewContext(source, undefined)).toBe(false)
  expect(() => reviewedReviewContext({ item, review: { ...review, item_id: 'other' } })).toThrowError(expect.objectContaining({ code: 'VALIDATION_ERROR' }))
  expect(() => reviewedReviewContext({ item, review, extra: true })).toThrowError(expect.objectContaining({ code: 'VALIDATION_ERROR' }))
})
