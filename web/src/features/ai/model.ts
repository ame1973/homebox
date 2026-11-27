import { z } from 'zod'
import { sameRecord } from '@/features/purchases/display'
import { fetchItemByIdentity, itemSchema, type Item } from '@/lib/api/catalog'
import { ApiError } from '@/lib/api/client'
import { idSchema, input } from '@/lib/api/domain'
import { fetchReviewPage, reviewSchema, type Review } from '@/lib/api/reviews'
import { readAllMetadata } from '@/lib/metadata'

export type ReviewContext = Readonly<{ item: Item; review: Review }>
export type ReviewScope = Readonly<{ itemID: string; reviewID: string }>
const scopeSchema: z.ZodType<ReviewScope> = z.strictObject({ itemID: idSchema, reviewID: idSchema })
const contextSchema: z.ZodType<ReviewContext> = z.strictObject({ item: itemSchema, review: reviewSchema })

export function reviewedReviewContext(value: unknown): ReviewContext {
  const source = input(contextSchema, value)
  if (source.review.item_id !== source.item.id) throw new ApiError('VALIDATION_ERROR')
  return source
}

export function sameReviewContext(first: ReviewContext | undefined, second: ReviewContext | undefined): boolean {
  return first === undefined || second === undefined ? first === second : sameRecord(first.item, second.item) && sameRecord(first.review, second.review)
}

// The selected live review scope is not a frozen snapshot. Bracket every page
// with actual Item reads; the server still validates both revisions at write time.
export async function readReviewContext(requested: ReviewScope, signal: AbortSignal): Promise<ReviewContext> {
  const scope = input(scopeSchema, requested)
  if (signal.aborted) throw new ApiError('REQUEST_ABORTED')
  const before = await fetchItemByIdentity(scope.itemID, signal)
  const rows = await readAllMetadata((query, signal) => fetchReviewPage({ ...query, item_id: scope.itemID }, signal), signal)
  const item = await fetchItemByIdentity(scope.itemID, signal)
  if (signal.aborted) throw new ApiError('REQUEST_ABORTED')
  if (item.id !== scope.itemID || !sameRecord(before, item) || rows.some((review) => review.item_id !== scope.itemID)) throw new ApiError('INVALID_RESPONSE')
  const review = rows.find((row) => row.id === scope.reviewID)
  if (!review) throw new ApiError('NOT_FOUND')
  try { return reviewedReviewContext({ item, review }) } catch { throw new ApiError('INVALID_RESPONSE') }
}
