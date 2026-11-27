import { createQuerySerializer } from 'openapi-fetch'
import { z } from 'zod'
import { apiClient, requestData, validText } from './client'
import { cursorSchema, idSchema, input, pageQuerySchema, revisionSchema, text } from './domain'
import { purchaseInstantSchema, validLivePage } from './purchases'
import type { components, operations } from './schema'

export type Review = components['schemas']['AIReview']
export type ReviewPage = components['schemas']['AIReviewList']
export type ReviewPageQuery = NonNullable<operations['get_ai_reviews']['parameters']['query']>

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

// One live page only; callers own cancellation and never treat the cursor as a proof.
export async function fetchReviewPage(query: ReviewPageQuery, signal: AbortSignal): Promise<ReviewPage> {
  const values = input(reviewPageQuerySchema, query)
  return requestData(signal, (signal) => apiClient.GET('/ai/reviews', { signal, params: { query: values } }), reviewPageSchema, 8_000,
    (page, response) => validLivePage(page, response, values) && page.data.every((review) =>
      (values.item_id === undefined || review.item_id === values.item_id) && (values.state === undefined || review.state === values.state)))
}
