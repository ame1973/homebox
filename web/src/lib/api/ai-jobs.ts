import { createQuerySerializer } from 'openapi-fetch'
import { z } from 'zod'
import { apiClient, requestData, validText } from './client'
import { cursorSchema, idSchema, input, pageQuerySchema } from './domain'
import { purchaseInstantSchema, validLivePage } from './purchases'
import type { components, operations } from './schema'

export type AIJobStatus = components['schemas']['AIJobStatus']
export type AIJobStatusPage = components['schemas']['AIJobList']
export type AIJobStatusQuery = NonNullable<operations['get_ai_jobs']['parameters']['query']>

const statusSchema = z.enum(['pending', 'leased', 'retry_wait', 'completed', 'failed', 'cancelled'])
const noPrototypeKey = (value: unknown) => !!value && typeof value === 'object' && !Array.isArray(value) && !Object.hasOwn(value, '__proto__')
const serializeQuery = createQuerySerializer<AIJobStatusQuery>()
const querySchema: z.ZodType<AIJobStatusQuery> = z.unknown().refine(noPrototypeKey)
  .pipe(pageQuerySchema.extend({ status: statusSchema.optional() }))
  .refine((query) => Object.values(query).every((value) => typeof value !== 'string' || validText(value, 0, value.length)) && serializeQuery(query).length <= 16_384)

// These are retained source claims, not a worker result or a job mutation proof.
const jobSchema: z.ZodType<AIJobStatus> = z.strictObject({
  id: idSchema, kind: z.enum(['ocr', 'embedding', 'classification', 'rebuild']), status: statusSchema,
  item_id: idSchema.nullable(), media_id: idSchema.nullable(), model_id: idSchema.nullable(), model_revision: idSchema.nullable(),
  content_sha256: z.string().regex(/^[a-f0-9]{64}(?![\s\S])/).nullable(), attempts: z.int().min(0), priority: z.int(),
  available_at: purchaseInstantSchema, lease_expires_at: purchaseInstantSchema.nullable(),
  created_at: purchaseInstantSchema, updated_at: purchaseInstantSchema, has_error_message: z.boolean(),
}).refine((job) => job.item_id !== null || job.media_id !== null)

// SQLite orders UTF-8 IDs as bytes; JavaScript UTF-16 ordering differs for astral text.
function orderedJobIDs(jobs: readonly AIJobStatus[]): boolean {
  const encoder = new TextEncoder()
  let previous: Uint8Array | undefined
  for (const job of jobs) {
    const current = encoder.encode(job.id)
    if (previous) {
      let index = 0
      while (index < previous.length && index < current.length && previous[index] === current[index]) index++
      if (index === current.length || index < previous.length && previous[index]! > current[index]!) return false
    }
    previous = current
  }
  return true
}

// Strict Zod objects can discard an own __proto__ key before validation.
const pageSchema: z.ZodType<AIJobStatusPage> = z.unknown().refine((value) => {
  if (!noPrototypeKey(value)) return false
  const rows = (value as { data?: unknown }).data
  return Array.isArray(rows) && rows.length <= 100 && rows.every(noPrototypeKey)
}).pipe(z.strictObject({ data: z.array(jobSchema).max(100), next_cursor: cursorSchema().nullable() })
  .refine((page) => orderedJobIDs(page.data)))

// One explicit, caller-cancellable live page; it is not a snapshot or an ETag.
export async function fetchAIJobStatusPage(query: AIJobStatusQuery, signal: AbortSignal): Promise<AIJobStatusPage> {
  const values = input(querySchema, query)
  return requestData(signal, (signal) => apiClient.GET('/ai/jobs', { signal, params: { query: values } }), pageSchema, 8_000,
    (page, response) => validLivePage(page, response, values) && page.data.every((job) => values.status === undefined || job.status === values.status))
}
