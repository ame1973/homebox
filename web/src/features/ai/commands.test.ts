import { beforeEach, expect, it, vi } from 'vitest'
import { ApiError } from '@/lib/api/client'
import * as api from '@/lib/api/reviews'
import { freezeReviewCommand, reviewCommandReadRoots, sendReviewCommand } from './commands'

vi.mock('@/lib/api/reviews', async (original) => ({ ...await original<typeof import('@/lib/api/reviews')>(), submitReviewDecision: vi.fn(), fetchReviewPage: vi.fn() }))
const item = { id: 'item/家\0', revision: 3, name: 'Actual Item', brand: null, model: null, category_id: null, description: '', notes: '',
  tracking_mode: 'individual', unit_code: 'pcs', base_unit: 'pcs', scale_factor: 1, status: 'active' } as const
const review = { id: 'review', revision: 7, item_id: item.id, field_key: 'keyword', raw_value: 'PrivateCandidate',
  corrected_value: null, state: 'needs_review', media_id: null, source_job_id: null, effective_value: null,
  confidence: null, model_id: null, reviewed_at: null } as const
const source = { item, review }
const accepted = { ...review, revision: 8, state: 'accepted', reviewed_at: '2026-11-27T00:00:00Z', effective_value: review.raw_value } as const

beforeEach(() => { vi.resetAllMocks(); vi.mocked(api.submitReviewDecision).mockResolvedValue(accepted) })

it('freezes the complete original source and correction with one new volatile key', () => {
  const itemDraft = { ...item, revision: Number(item.revision) }, reviewDraft = { ...review, raw_value: String(review.raw_value) }
  const decision = { action: 'correct' as const, corrected_value: 'Reviewed 家\0' }
  const first = freezeReviewCommand({ source: { item: itemDraft, review: reviewDraft }, decision })
  const second = freezeReviewCommand({ source, decision })
  itemDraft.revision = 4; reviewDraft.raw_value = 'Changed'; decision.corrected_value = 'Changed'
  expect(first.source).toEqual(source); expect(first.decision).toEqual({ action: 'correct', corrected_value: 'Reviewed 家\0' })
  expect(first.key).toMatch(/^[0-9a-f-]{36}$/); expect(first.key).not.toBe(second.key)
  expect(Object.isFrozen(first)).toBe(true); expect(Object.isFrozen(first.source.item)).toBe(true); expect(Object.isFrozen(first.source.review)).toBe(true)
  expect(Object.isFrozen(first.decision)).toBe(true); expect(first).not.toHaveProperty('csrfToken'); expect(first).not.toHaveProperty('signal')
})

it.each([{ action: 'accept' } as const, { action: 'correct', corrected_value: 'fixed' } as const, { action: 'reject' } as const])(
  'dispatches one explicit %s with the frozen source, fresh CSRF and caller signal', async (decision) => {
    const command = freezeReviewCommand({ source, decision }), signal = new AbortController().signal
    await sendReviewCommand(command, 'fresh-csrf', signal)
    expect(api.submitReviewDecision).toHaveBeenCalledExactlyOnceWith(decision, { review, item, csrfToken: 'fresh-csrf', idempotencyKey: command.key, signal })
    expect(api.fetchReviewPage).not.toHaveBeenCalled()
  },
)

it.each([
  { source: { ...source, item: { ...item, id: 'other' } }, decision: { action: 'accept' } },
  { source: { ...source, review: { ...review, id: '' } }, decision: { action: 'accept' } },
  { source: { ...source, review: { ...review, field_key: 'category' } }, decision: { action: 'accept' } },
  { source, decision: { action: 'correct' } }, { source, decision: { action: 'correct', corrected_value: '' } },
  { source, decision: { action: 'accept', corrected_value: 'hidden' } },
])('rejects malformed or unsupported reviewed proposals %# before dispatch', async (proposal) => {
  expect(() => freezeReviewCommand(proposal as never)).toThrowError(expect.objectContaining({ code: 'VALIDATION_ERROR' }))
  expect(api.submitReviewDecision).not.toHaveBeenCalled()
  await expect(sendReviewCommand({ ...proposal, key: 'original-key' } as never, 'csrf', new AbortController().signal)).rejects.toMatchObject({ code: 'VALIDATION_ERROR' })
  expect(api.submitReviewDecision).not.toHaveBeenCalled()
})

it.each(['title', 'brand', 'model'] as const)('freezes a bounded %s decision with the unchanged Item and review proofs', async (field) => {
  const selected = { item, review: { ...review, field_key: field, raw_value: '家'.repeat(300) } }
  const command = freezeReviewCommand({ source: selected, decision: { action: 'accept' } })
  await sendReviewCommand(command, 'csrf', new AbortController().signal)
  expect(api.submitReviewDecision).toHaveBeenCalledExactlyOnceWith(command.decision, expect.objectContaining({ review: selected.review, item, idempotencyKey: command.key }))
  const invalid = { source: { item, review: { ...selected.review, raw_value: '家'.repeat(301) } }, decision: { action: 'accept' as const } }
  expect(() => freezeReviewCommand(invalid)).toThrowError(expect.objectContaining({ code: 'VALIDATION_ERROR' }))
  expect(freezeReviewCommand({ ...invalid, decision: { action: 'reject' } }).decision).toEqual({ action: 'reject' })
})

it.each(['category', 'tag'] as const)('permits a %s rejection but requires a target for application', async (field) => {
  const selected = { item, review: { ...review, field_key: field } }
  const command = freezeReviewCommand({ source: selected, decision: { action: 'reject' } })
  await sendReviewCommand(command, 'csrf', new AbortController().signal)
  expect(api.submitReviewDecision).toHaveBeenCalledExactlyOnceWith(command.decision, expect.objectContaining({ review: selected.review, item, idempotencyKey: command.key }))
  expect(() => freezeReviewCommand({ source: selected, decision: { action: 'accept' } })).toThrowError(expect.objectContaining({ code: 'VALIDATION_ERROR' }))
  expect(() => freezeReviewCommand({ source: selected, decision: { action: 'correct', corrected_value: 'other' } })).toThrowError(expect.objectContaining({ code: 'VALIDATION_ERROR' }))
})

it('freezes and dispatches the exact reviewed category path without rebasing', async () => {
  const selected = { item, review: { ...review, field_key: 'category' } }
  const path = [{ id: 'leaf', name: 'Selected', revision: 8 }, { id: 'root', name: 'Root', revision: 3 }]
  const command = freezeReviewCommand({ source: selected, decision: { action: 'correct', corrected_value: 'Selected', category_path: path } })
  path[0]!.name = 'Changed'
  await sendReviewCommand(command, 'csrf', new AbortController().signal)
  expect(command.decision).toEqual({ action: 'correct', corrected_value: 'Selected', category_path: [{ id: 'leaf', name: 'Selected', revision: 8 }, { id: 'root', name: 'Root', revision: 3 }] })
  expect(Object.isFrozen(command.decision.category_path)).toBe(true)
  expect(Object.isFrozen(command.decision.category_path![0])).toBe(true)
  expect(api.submitReviewDecision).toHaveBeenCalledExactlyOnceWith(command.decision, expect.objectContaining({ review: selected.review, item, idempotencyKey: command.key }))
  const tooLarge = Array.from({ length: 200 }, (_, index) => ({ id: String(index), name: '😀'.repeat(200), revision: 1 }))
  expect(() => freezeReviewCommand({ source: selected, decision: { action: 'accept', category_path: tooLarge } })).toThrowError(expect.objectContaining({ code: 'VALIDATION_ERROR' }))
})

it('freezes and dispatches the exact reviewed Tag target without rebasing', async () => {
  const selected = { item, review: { ...review, field_key: 'tag' } }
  const target = { id: 'tag', name: 'Selected', revision: 8 }
  const command = freezeReviewCommand({ source: selected, decision: { action: 'correct', corrected_value: 'Selected', tag_target: target } })
  target.name = 'Changed'; target.revision = 9
  await sendReviewCommand(command, 'csrf', new AbortController().signal)
  expect(command.decision).toEqual({ action: 'correct', corrected_value: 'Selected', tag_target: { id: 'tag', name: 'Selected', revision: 8 } })
  expect(Object.isFrozen(command.decision.tag_target)).toBe(true)
  expect(api.submitReviewDecision).toHaveBeenCalledExactlyOnceWith(command.decision, expect.objectContaining({ review: selected.review, item, idempotencyKey: command.key }))
})

it('does not accept a caller-supplied key while freezing a new review', () => {
  expect(() => freezeReviewCommand({ source, decision: { action: 'reject' }, key: 'caller-key' } as never)).toThrowError(expect.objectContaining({ code: 'VALIDATION_ERROR' }))
})

it('requires explicit original-key reconciliation and never retries after reconnect', async () => {
  const command = freezeReviewCommand({ source, decision: { action: 'accept' } }), first = new AbortController().signal, next = new AbortController().signal
  vi.mocked(api.submitReviewDecision).mockRejectedValueOnce(new ApiError('NETWORK_ERROR')).mockResolvedValueOnce(accepted)
  await expect(sendReviewCommand(command, 'first-csrf', first)).rejects.toMatchObject({ code: 'NETWORK_ERROR' })
  window.dispatchEvent(new Event('online')); expect(api.submitReviewDecision).toHaveBeenCalledTimes(1)
  expect(await sendReviewCommand(command, 'next-csrf', next)).toEqual(accepted)
  expect(api.submitReviewDecision).toHaveBeenNthCalledWith(2, command.decision, { review, item, csrfToken: 'next-csrf', idempotencyKey: command.key, signal: next })
  await expect(sendReviewCommand({ ...command, key: 'short' }, 'csrf', next)).rejects.toMatchObject({ code: 'VALIDATION_ERROR' })
})

it('freezes and explicitly reconciles a retained review identity that cannot be a path', async () => {
  const selected = { item, review: { ...review, id: 'legacy/review\0😀' } }
  const command = freezeReviewCommand({ source: selected, decision: { action: 'reject' } })
  vi.mocked(api.submitReviewDecision).mockRejectedValueOnce(new ApiError('NETWORK_ERROR')).mockResolvedValueOnce({ ...accepted, id: selected.review.id })
  await expect(sendReviewCommand(command, 'first-csrf', new AbortController().signal)).rejects.toMatchObject({ code: 'NETWORK_ERROR' })
  window.dispatchEvent(new Event('online')); expect(api.submitReviewDecision).toHaveBeenCalledTimes(1)
  const again = new AbortController().signal
  await sendReviewCommand(command, 'fresh-csrf', again)
  expect(api.submitReviewDecision).toHaveBeenNthCalledWith(2, command.decision, { review: selected.review, item, csrfToken: 'fresh-csrf', idempotencyKey: command.key, signal: again })
})

it('invalidates only the affected taxonomy for an applied classification', () => {
  const common = [['reviews'], ['catalog'], ['holdings'], ['purchases'], ['assets'], ['media'], ['system', 'sync-status']]
  const freeText = freezeReviewCommand({ source, decision: { action: 'accept' } })
  expect(reviewCommandReadRoots(freeText)).toEqual(common)
  const category = { item, review: { ...review, field_key: 'category' } }
  const rejected = freezeReviewCommand({ source: category, decision: { action: 'reject' } })
  expect(reviewCommandReadRoots(rejected)).toEqual(common)
  const applied = freezeReviewCommand({ source: category, decision: { action: 'accept', category_path: [{ id: 'leaf', name: 'Selected', revision: 2 }] } })
  expect(reviewCommandReadRoots(applied)).toEqual([...common, ['taxonomy', 'categories']])
  const tag = { item, review: { ...review, field_key: 'tag' } }
  const tagRejected = freezeReviewCommand({ source: tag, decision: { action: 'reject' } })
  expect(reviewCommandReadRoots(tagRejected)).toEqual(common)
  const tagApplied = freezeReviewCommand({ source: tag, decision: { action: 'accept', tag_target: { id: 'tag', name: 'Selected', revision: 2 } } })
  expect(reviewCommandReadRoots(tagApplied)).toEqual([...common, ['taxonomy', 'tags']])
})
