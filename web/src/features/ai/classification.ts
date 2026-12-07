import { sameRecord } from '@/features/purchases/display'
import { readCategoryTree, readTags, type CategoryTree, type TagIndex } from '@/features/taxonomy/model'
import { fetchItemByIdentity } from '@/lib/api/catalog'
import { fetchItemTagsPageByIdentity, itemTagsSchema } from '@/lib/api/catalog-links'
import { ApiError } from '@/lib/api/client'
import { idSchema, input } from '@/lib/api/domain'
import { checkedReviewDecision, type ReviewCategoryProof, type ReviewDecision, type ReviewTagProof } from '@/lib/api/reviews'
import type { Tag } from '@/lib/api/taxonomy'
import { hierarchyPath, readAllMetadata } from '@/lib/metadata'
import { readReviewContext, reviewedReviewContext, sameReviewContext, type ReviewContext, type ReviewScope } from './model'

export type ReviewClassification =
  | Readonly<{ kind: 'category'; source: ReviewContext; categories: CategoryTree }>
  | Readonly<{ kind: 'tag'; source: ReviewContext; assigned: readonly Tag[]; available: TagIndex }>

export type ClassificationChoice =
  | Readonly<{ kind: 'category'; source: ReviewContext; currentPath: readonly ReviewCategoryProof[]; targetPath: readonly ReviewCategoryProof[] }>
  | Readonly<{ kind: 'tag'; source: ReviewContext; assigned: readonly Tag[]; target: ReviewTagProof; alreadyAssigned: boolean; canApply: boolean }>

// These pages are live, not a snapshot. Bracketing catches ordinary Item changes;
// the server must still validate the selected target and both original revisions.
export async function readReviewClassification(scope: ReviewScope, signal: AbortSignal): Promise<ReviewClassification> {
  if (signal.aborted) throw new ApiError('REQUEST_ABORTED')
  const source = await readReviewContext(scope, signal)
  if (signal.aborted) throw new ApiError('REQUEST_ABORTED')
  let result: ReviewClassification
  if (source.review.field_key === 'category') {
    const categories = await readCategoryTree(signal)
    if (source.item.category_id !== null && !categories.byID.has(source.item.category_id)) throw new ApiError('INVALID_RESPONSE')
    result = { kind: 'category', source, categories }
  } else if (source.review.field_key === 'tag') {
    const assigned = await readAllMetadata((query, signal) => fetchItemTagsPageByIdentity(source.item.id, query, signal), signal)
    const available = await readTags(signal)
    if (assigned.some((tag) => !sameRecord(tag, available.byID.get(tag.id)))) throw new ApiError('INVALID_RESPONSE')
    result = { kind: 'tag', source, assigned, available }
  } else throw new ApiError('VALIDATION_ERROR')
  const current = await fetchItemByIdentity(source.item.id, signal)
  if (signal.aborted) throw new ApiError('REQUEST_ABORTED')
  if (!sameRecord(source.item, current)) throw new ApiError('INVALID_RESPONSE')
  return result
}

// A candidate is text, not a classification identity. The caller must explicitly
// choose an ID from this completed live source; never infer one from its label.
export function classificationChoice(source: ReviewClassification, targetID: string): ClassificationChoice {
  const id = input(idSchema, targetID)
  const context = reviewedReviewContext(source.source)
  if (source.kind !== context.review.field_key) throw new ApiError('VALIDATION_ERROR')
  if (source.kind === 'category') {
    if (!source.categories.byID.has(id)) throw new ApiError('NOT_FOUND')
    const path = (value: string | null): ReviewCategoryProof[] => hierarchyPath(source.categories, value).reverse()
      .map(({ id, name, revision }) => ({ id, name, revision }))
    return { kind: 'category', source: context, currentPath: path(context.item.category_id), targetPath: path(id) }
  }
  const target = source.available.byID.get(id)
  if (!target) throw new ApiError('NOT_FOUND')
  const assigned = source.assigned.map(({ id, name, revision }) => ({ id, name, revision }))
  const alreadyAssigned = assigned.some((tag) => tag.id === id)
  const canApply = alreadyAssigned || itemTagsSchema.safeParse({ tag_ids: [...assigned.map((tag) => tag.id), id] }).success
  return { kind: 'tag', source: context, assigned, target: { id: target.id, name: target.name, revision: target.revision }, alreadyAssigned, canApply }
}

export function sameClassificationChoice(first: ClassificationChoice | undefined, second: ClassificationChoice | undefined): boolean {
  if (!first || !second) return first === second
  if (!sameReviewContext(first.source, second.source)) return false
  if (first.kind === 'category' && second.kind === 'category') {
    const samePath = (a: readonly ReviewCategoryProof[], b: readonly ReviewCategoryProof[]) => a.length === b.length && a.every((row, index) => sameRecord(row, b[index]))
    return samePath(first.currentPath, second.currentPath) && samePath(first.targetPath, second.targetPath)
  }
  if (first.kind === 'tag' && second.kind === 'tag') {
    const assigned = new Map(second.assigned.map((tag) => [tag.id, tag]))
    return first.assigned.length === second.assigned.length && assigned.size === second.assigned.length &&
      new Set(first.assigned.map((tag) => tag.id)).size === first.assigned.length && first.assigned.every((tag) => sameRecord(tag, assigned.get(tag.id))) &&
      sameRecord(first.target, second.target) && first.alreadyAssigned === second.alreadyAssigned && first.canApply === second.canApply
  }
  return false
}

// Correction is exactly the selected real name. The reviewed command separately
// freezes this body, original Item/review snapshots and idempotency key.
export function classificationDecision(choice: ClassificationChoice, action: 'accept' | 'correct'): ReviewDecision {
  const source = reviewedReviewContext(choice.source)
  if (source.review.field_key !== choice.kind || action !== 'accept' && action !== 'correct') throw new ApiError('VALIDATION_ERROR')
  let decision: ReviewDecision
  if (choice.kind === 'category') {
    decision = action === 'accept' ? { action, category_path: choice.targetPath }
      : { action, corrected_value: choice.targetPath[0]?.name ?? '', category_path: choice.targetPath }
  } else {
    const assigned = choice.assigned.find((tag) => tag.id === choice.target.id)
    if (assigned ? !sameRecord(assigned, choice.target) : !itemTagsSchema.safeParse({ tag_ids: [...choice.assigned.map((tag) => tag.id), choice.target.id] }).success) {
      throw new ApiError('VALIDATION_ERROR')
    }
    decision = action === 'accept' ? { action, tag_target: choice.target }
      : { action, corrected_value: choice.target.name, tag_target: choice.target }
  }
  return checkedReviewDecision(source.review, decision, source.item.revision)
}
