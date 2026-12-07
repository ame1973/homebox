import { createQuerySerializer } from 'openapi-fetch'
import { z } from 'zod'
import { apiClient, requestData, validText, type WriteContext } from './client'
import { itemSchema, type Item } from './catalog'
import { cursorSchema, idSchema, input, pageQuerySchema, pathIDSchema, revisionHeaders, revisionSchema, text } from './domain'
import { purchaseInstantSchema, validLivePage } from './purchases'
import type { components, operations } from './schema'

export type Review = components['schemas']['AIReview']
export type ReviewPage = components['schemas']['AIReviewList']
export type ReviewPageQuery = NonNullable<operations['get_ai_reviews']['parameters']['query']>
export type ReviewCategoryProof = NonNullable<components['schemas']['ReviewInput']['category_path']>[number]
export type ReviewTagProof = NonNullable<components['schemas']['ReviewInput']['tag_target']>
type ReviewTarget =
  | Readonly<{ category_path?: never; tag_target?: never }>
  | Readonly<{ category_path: readonly ReviewCategoryProof[]; tag_target?: never }>
  | Readonly<{ category_path?: never; tag_target: ReviewTagProof }>
export type ReviewDecision = Readonly<
  ({ action: 'accept'; corrected_value?: never } & ReviewTarget) |
  { action: 'reject'; corrected_value?: never; category_path?: never; tag_target?: never } |
  ({ action: 'correct'; corrected_value: string } & ReviewTarget)
>
export type ReviewWriteContext = WriteContext & Readonly<{ review: Review; item: Item; expectedRevision?: never }>

const stateSchema = z.enum(['needs_review', 'accepted', 'corrected', 'rejected'])

// Candidate text is private source, not proof that a machine or person approved it.
export const reviewSchema: z.ZodType<Review> = z.strictObject({
  id: idSchema, revision: revisionSchema, item_id: idSchema, field_key: text(1, 100), raw_value: text(0, 10000),
  corrected_value: text(0, 10000).nullable(), state: stateSchema, media_id: idSchema.nullable(), source_job_id: idSchema.nullable(),
  effective_value: text(0, 10000).nullable(), confidence: z.number().min(0).max(1).nullable(), model_id: idSchema.nullable(),
  reviewed_at: purchaseInstantSchema.nullable(),
}).refine((review) => {
  switch (review.state) {
    case 'needs_review': return review.effective_value === null
    case 'rejected': return review.reviewed_at !== null && review.effective_value === null
    case 'accepted': return review.reviewed_at !== null && review.effective_value === review.raw_value
    case 'corrected': return review.reviewed_at !== null && review.corrected_value !== null && review.effective_value === review.corrected_value
  }
})

const reviewPageSchema: z.ZodType<ReviewPage> = z.strictObject({ data: z.array(reviewSchema).max(100), next_cursor: cursorSchema().nullable() })
  .refine((page) => new Set(page.data.map((review) => review.id)).size === page.data.length)
const serializeQuery = createQuerySerializer<ReviewPageQuery>()
const reviewPageQuerySchema: z.ZodType<ReviewPageQuery> = pageQuerySchema.extend({ state: stateSchema.optional(), item_id: idSchema.optional() })
  .refine((query) => Object.values(query).every((value) => typeof value !== 'string' || validText(value, 0, value.length)) && serializeQuery(query).length <= 16_384)

const classificationProofSchema: z.ZodType<ReviewTagProof> = z.strictObject({ id: idSchema, name: text(1, 200), revision: revisionSchema })
const categoryPathSchema = z.array(classificationProofSchema).min(1).max(1024)
  .refine((path) => new Set(path.map((category) => category.id)).size === path.length)
export const reviewDecisionSchema: z.ZodType<ReviewDecision> = z.union([
  z.strictObject({ action: z.literal('accept'), category_path: z.undefined().optional(), tag_target: z.undefined().optional() }),
  z.strictObject({ action: z.literal('accept'), category_path: categoryPathSchema, tag_target: z.undefined().optional() }),
  z.strictObject({ action: z.literal('accept'), category_path: z.undefined().optional(), tag_target: classificationProofSchema }),
  z.strictObject({ action: z.literal('reject') }),
  z.strictObject({ action: z.literal('correct'), corrected_value: text(1, 10000), category_path: z.undefined().optional(), tag_target: z.undefined().optional() }),
  z.strictObject({ action: z.literal('correct'), corrected_value: text(1, 10000), category_path: categoryPathSchema, tag_target: z.undefined().optional() }),
  z.strictObject({ action: z.literal('correct'), corrected_value: text(1, 10000), category_path: z.undefined().optional(), tag_target: classificationProofSchema }),
])
export const reviewWritableField = z.enum(['keyword', 'specification', 'title', 'brand', 'model'])
export const reviewRejectableField = z.union([reviewWritableField, z.enum(['category', 'tag'])])

export function checkedReviewDecision(review: Review, decision: unknown, itemRevision: number): ReviewDecision {
  const values = input(reviewDecisionSchema, decision)
  const field = input(reviewRejectableField, review.field_key)
  if (field === 'category' && values.action !== 'reject') {
    const path = input(categoryPathSchema, values.category_path)
    if (values.action === 'correct') input(z.literal(path[0]!.name), values.corrected_value)
  } else if (field === 'tag' && values.action !== 'reject') {
    const target = input(classificationProofSchema, values.tag_target)
    if (values.action === 'correct') input(z.literal(target.name), values.corrected_value)
  } else if (values.action !== 'reject') {
    input(reviewWritableField, field)
  }
  if (field !== 'category') input(z.undefined(), values.category_path)
  if (field !== 'tag') input(z.undefined(), values.tag_target)
  if ((field === 'title' || field === 'brand' || field === 'model') && values.action !== 'reject') {
    input(text(field === 'title' ? 1 : 0, 300), values.action === 'accept' ? review.raw_value : values.corrected_value)
  }
  input(z.number().max(128 * 1024), new TextEncoder().encode(JSON.stringify({ ...values, item_revision: itemRevision })).byteLength)
  return values
}

// One live page only; callers own cancellation and never treat the cursor as a proof.
export async function fetchReviewPage(query: ReviewPageQuery, signal: AbortSignal): Promise<ReviewPage> {
  const values = input(reviewPageQuerySchema, query)
  return requestData(signal, (signal) => apiClient.GET('/ai/reviews', { signal, params: { query: values } }), reviewPageSchema, 8_000,
    (page, response) => validLivePage(page, response, values) && page.data.every((review) =>
      (values.item_id === undefined || review.item_id === values.item_id) && (values.state === undefined || review.state === values.state)))
}

// A caller must retain the actual reviewed candidate and Item together with the
// original key. This sends once and never installs a frozen reply as current data.
export async function submitReviewDecision(decision: ReviewDecision, context: ReviewWriteContext): Promise<Review> {
  const review = input(reviewSchema, context.review)
  const item = input(itemSchema, context.item)
  const id = input(idSchema, review.id)
  input(z.undefined(), context.expectedRevision)
  input(z.literal(review.item_id), item.id)
  const values = checkedReviewDecision(review, decision, item.revision)
  const body = { ...values, item_revision: item.revision }
  const headers = revisionHeaders({ ...context, expectedRevision: review.revision })
  // Go and browser path escaping differ for some valid retained IDs. Keep the
  // original path only for unreserved ASCII; all other IDs use the exact query.
  const pathSafe = pathIDSchema.safeParse(id).success && !/[^A-Za-z0-9._~-]/u.test(id)
  return requestData(context.signal, (signal) => pathSafe
    ? apiClient.PATCH('/ai/reviews/{id}', { signal, body, params: { path: { id }, header: headers } })
    : apiClient.PATCH('/ai/reviews-by-identity', { signal, body, params: { query: { id }, header: headers } }), reviewSchema, 30_000,
    (result, response) => response.headers.get('ETag') === `"${result.revision}"` && result.id === review.id && result.item_id === item.id &&
      result.revision === review.revision + 1 && result.field_key === review.field_key && result.raw_value === review.raw_value &&
      result.media_id === review.media_id && result.source_job_id === review.source_job_id && result.confidence === review.confidence && result.model_id === review.model_id &&
      result.state === (values.action === 'accept' ? 'accepted' : values.action === 'correct' ? 'corrected' : 'rejected') &&
      result.corrected_value === (values.action === 'correct' ? values.corrected_value : review.corrected_value))
}
