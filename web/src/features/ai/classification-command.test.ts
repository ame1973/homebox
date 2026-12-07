import { beforeEach, expect, it, vi } from 'vitest'
import { buildCategoryTree, buildTags } from '@/features/taxonomy/model'
import { ApiError } from '@/lib/api/client'
import * as api from '@/lib/api/reviews'
import type { Category, Tag } from '@/lib/api/taxonomy'
import { classificationChoice, classificationDecision, type ClassificationChoice, type ReviewClassification } from './classification'
import { freezeReviewCommand, sendReviewCommand } from './commands'

vi.mock('@/lib/api/reviews', async (original) => ({ ...await original<typeof import('@/lib/api/reviews')>(), submitReviewDecision: vi.fn() }))

const item = { id: 'item/家\0', revision: 3, name: 'Actual', brand: null, model: null, category_id: 'old', description: '', notes: '',
  tracking_mode: 'individual', unit_code: 'pcs', base_unit: 'pcs', scale_factor: 1, status: 'active' } as const
const review = { id: 'review', revision: 7, item_id: item.id, field_key: 'category', raw_value: 'Private candidate',
  corrected_value: null, state: 'needs_review', media_id: null, source_job_id: null, effective_value: null,
  confidence: null, model_id: null, reviewed_at: null } as const
const category = (id: string, parent_id: string | null, name = id, revision = 1): Category => ({ id, parent_id, name, revision })
const tag = (id: string, name = id, revision = 1): Tag => ({ id, name, revision })
const signal = () => new AbortController().signal

function categoryProposal(action: 'accept' | 'correct' = 'accept') {
  const source = { item: { ...item }, review: { ...review } }
  const data: ReviewClassification = { kind: 'category', source, categories: buildCategoryTree([
    category('root', null, 'Root', 3), category('old', 'root', 'Same', 4), category('new\0', 'root', 'Same', 5),
  ]) }
  const classification = classificationChoice(data, 'new\0')
  return { source: classification.source, decision: classificationDecision(classification, action), classification }
}
function tagProposal(action: 'accept' | 'correct' = 'accept', count = 1, selected = 'new\0') {
  const source = { item: { ...item }, review: { ...review, field_key: 'tag' } }
  const assigned = Array.from({ length: count }, (_, i) => tag(`assigned-${i}`, `Assigned ${i}`, i + 1))
  const available = buildTags([...assigned, tag('new\0', ' New\r\né ', 8)])
  const data: ReviewClassification = { kind: 'tag', source, assigned, available }
  const classification = classificationChoice(data, selected)
  return { source: classification.source, decision: classificationDecision(classification, action), classification }
}

beforeEach(() => {
  vi.resetAllMocks()
  vi.mocked(api.submitReviewDecision).mockResolvedValue({ ...review, revision: 8, state: 'accepted', effective_value: review.raw_value, reviewed_at: '2026-12-07T00:00:00Z' })
})

it.each(['accept', 'correct'] as const)('freezes the complete Category impact and sends only the original %s wire decision', async (action) => {
  const proposal = categoryProposal(action), command = freezeReviewCommand(proposal)
  const before = structuredClone(proposal.classification)
  if (proposal.classification.kind !== 'category' || command.classification?.kind !== 'category') throw new Error('expected Category choice')
  ;(proposal.classification.currentPath[0] as { name: string }).name = 'Changed current'
  ;(proposal.classification.targetPath[0] as { name: string }).name = 'Changed target'
  ;(proposal.classification.source.item as { name: string }).name = 'Changed owner'
  expect(command.classification).toEqual(before)
  expect(Object.isFrozen(command.classification)).toBe(true); expect(Object.isFrozen(command.classification.currentPath)).toBe(true)
  expect(Object.isFrozen(command.classification.targetPath[0])).toBe(true); expect(Object.isFrozen(command.classification.source.item)).toBe(true)
  await sendReviewCommand(command, 'csrf', signal())
  expect(api.submitReviewDecision).toHaveBeenCalledExactlyOnceWith(command.decision, expect.objectContaining({ item, review, csrfToken: 'csrf', idempotencyKey: command.key }))
  const sentContext = vi.mocked(api.submitReviewDecision).mock.calls[0]![1]
  expect(Object.keys(sentContext).sort()).toEqual(['csrfToken', 'idempotencyKey', 'item', 'review', 'signal'])
  expect(command.decision).not.toHaveProperty('classification')
})

it.each(['accept', 'correct'] as const)('freezes the complete Tag impact and retains it through an uncertain %s reconciliation', async (action) => {
  const proposal = tagProposal(action, 105, 'assigned-104'), command = freezeReviewCommand(proposal)
  if (proposal.classification.kind !== 'tag' || command.classification?.kind !== 'tag') throw new Error('expected Tag choice')
  const original = structuredClone(command.classification)
  ;(proposal.classification.assigned[0] as { name: string }).name = 'Changed'
  ;(proposal.classification.target as { name: string }).name = 'Changed'
  expect(command.classification).toEqual(original)
  expect(command.classification.assigned).toHaveLength(105)
  expect(Object.isFrozen(command.classification.assigned)).toBe(true); expect(Object.isFrozen(command.classification.assigned[0])).toBe(true)
  vi.mocked(api.submitReviewDecision).mockRejectedValueOnce(new ApiError('NETWORK_ERROR')).mockResolvedValueOnce({ ...review, field_key: 'tag', revision: 8, state: 'accepted', effective_value: review.raw_value, reviewed_at: '2026-12-07T00:00:00Z' })
  const first = signal(), second = signal()
  await expect(sendReviewCommand(command, 'first', first)).rejects.toMatchObject({ code: 'NETWORK_ERROR' })
  window.dispatchEvent(new Event('online')); expect(api.submitReviewDecision).toHaveBeenCalledTimes(1)
  await sendReviewCommand(command, 'second', second)
  expect(api.submitReviewDecision).toHaveBeenNthCalledWith(2, command.decision, expect.objectContaining({ item, review: proposal.source.review, csrfToken: 'second', idempotencyKey: command.key, signal: second }))
  expect(command.classification).toEqual(original)
})

it('does not associate a choice with a different Item, review, action or target', async () => {
  const proposal = categoryProposal(), categoryChoice = proposal.classification
  if (categoryChoice.kind !== 'category') throw new Error('expected Category choice')
  const changedSource = { ...proposal.source, item: { ...proposal.source.item, revision: 4 } }
  const changedCandidate = { ...proposal.source, review: { ...proposal.source.review, raw_value: 'Other candidate' } }
  const differentTarget = { action: 'accept', category_path: [{ id: 'old', name: 'Same', revision: 4 }, { id: 'root', name: 'Root', revision: 3 }] }
  const values = [
    { ...proposal, source: changedSource }, { ...proposal, source: changedCandidate },
    { ...proposal, decision: differentTarget }, { ...proposal, decision: { action: 'reject' } },
    { ...proposal, classification: { ...categoryChoice, kind: 'tag' } },
    { ...proposal, classification: { ...categoryChoice, source: changedCandidate } },
    { ...proposal, classification: { ...categoryChoice, extra: true } },
  ]
  for (const value of values) {
    expect(() => freezeReviewCommand(value as never)).toThrowError(expect.objectContaining({ code: 'VALIDATION_ERROR' }))
    await expect(sendReviewCommand({ ...value, key: 'original-key' } as never, 'csrf', signal())).rejects.toMatchObject({ code: 'VALIDATION_ERROR' })
  }
  expect(api.submitReviewDecision).not.toHaveBeenCalled()
})

it('rejects contradictory Category paths and malformed or special raw fields', () => {
  const proposal = categoryProposal(), choice = proposal.classification
  if (choice.kind !== 'category') throw new Error('expected Category choice')
  const bad = [
    { ...choice, currentPath: [] },
    { ...choice, currentPath: [{ id: 'other', name: 'Other', revision: 1 }] },
    { ...choice, currentPath: [choice.currentPath[0], choice.currentPath[0]] },
    { ...choice, targetPath: [choice.targetPath[0], choice.targetPath[0]] },
    { ...choice, currentPath: [choice.currentPath[0], { ...choice.currentPath[1], name: 'Wrong shared root' }] },
    { ...choice, currentPath: [choice.currentPath[0], { id: 'root', name: 'Root', revision: 3 }, { id: 'other-root', name: 'Other', revision: 1 }] },
    { ...choice, targetPath: [] },
    { ...choice, targetPath: [{ ...choice.targetPath[0], revision: 0 }] },
    JSON.parse(JSON.stringify(choice).replace(/}$/, ',"__proto__":{"hidden":true}}')),
    { ...choice, source: JSON.parse(JSON.stringify(choice.source).replace(/}$/, ',"__proto__":true}')) },
    { ...choice, source: { ...choice.source, item: JSON.parse(JSON.stringify(choice.source.item).replace(/}$/, ',"__proto__":true}')) } },
    { ...choice, targetPath: [JSON.parse('{"id":"new\\u0000","name":"Same","revision":5,"__proto__":true}'), choice.targetPath[1]] },
  ]
  for (const classification of bad) expect(() => freezeReviewCommand({ ...proposal, classification } as never)).toThrowError(expect.objectContaining({ code: 'VALIDATION_ERROR' }))
  expect(api.submitReviewDecision).not.toHaveBeenCalled()
})

it('rejects inconsistent Tag membership and flags instead of hiding a changed impact', () => {
  const proposal = tagProposal(), choice = proposal.classification
  if (choice.kind !== 'tag') throw new Error('expected Tag choice')
  const bad: unknown[] = [
    { ...choice, assigned: [choice.assigned[0], choice.assigned[0]] },
    { ...choice, assigned: [choice.assigned[0], { id: 'other', name: choice.assigned[0]?.name, revision: 1 }] },
    { ...choice, assigned: [{ ...choice.assigned[0], name: '\ud800' }] },
    { ...choice, alreadyAssigned: true }, { ...choice, canApply: false },
    { ...choice, target: { ...choice.target, name: 'Different' } },
    { ...choice, assigned: [...choice.assigned, { ...choice.target, revision: 99 }], alreadyAssigned: true },
    { ...choice, target: JSON.parse('{"id":"new\\u0000","name":"tag","revision":1,"__proto__":true}') },
  ]
  for (const classification of bad) expect(() => freezeReviewCommand({ ...proposal, classification } as never)).toThrowError(expect.objectContaining({ code: 'VALIDATION_ERROR' }))
  expect(api.submitReviewDecision).not.toHaveBeenCalled()
})

it('keeps a long existing Category ancestry without imposing the target proof limit on it', () => {
  const rows = Array.from({ length: 1030 }, (_, i) => category(`node-${i}`, i === 0 ? null : `node-${i - 1}`))
  const source = { item: { ...item, category_id: 'node-1029' }, review }
  const data: ReviewClassification = { kind: 'category', source, categories: buildCategoryTree(rows) }
  const classification = classificationChoice(data, 'node-0')
  const decision = classificationDecision(classification, 'accept')
  const command = freezeReviewCommand({ source: classification.source, decision, classification })
  expect(command.classification?.kind === 'category' && command.classification.currentPath).toHaveLength(1030)
  expect(command.decision.category_path).toEqual([{ id: 'node-0', name: 'node-0', revision: 1 }])
})

it('retains compatibility for commands without an optional displayed classification impact', () => {
  const { source, decision } = categoryProposal()
  const command = freezeReviewCommand({ source, decision })
  expect(command).not.toHaveProperty('classification')
})

it('does not fabricate a valid command from an unselected or over-limit target', () => {
  const { source, decision, classification } = tagProposal()
  if (classification.kind !== 'tag') throw new Error('expected Tag choice')
  const assigned = Array.from({ length: 100 }, (_, i) => tag(`tag-${i}`))
  const overLimit: ClassificationChoice = { ...classification, assigned, alreadyAssigned: false, canApply: false }
  expect(() => freezeReviewCommand({ source, decision, classification: overLimit })).toThrowError(expect.objectContaining({ code: 'VALIDATION_ERROR' }))
})
