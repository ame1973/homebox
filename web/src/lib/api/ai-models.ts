import { z } from 'zod'
import { apiClient, requestData } from './client'
import { idSchema, noPrototypeKey, orderedUTF8, text } from './domain'
import type { components } from './schema'

export type AIModelSource = components['schemas']['AIModelSource']
export type AIModelRegistry = components['schemas']['AIModelRegistry']

// These are retained claims, not an installed model, manifest or mutation proof.
const modelSchema: z.ZodType<AIModelSource> = z.strictObject({
  model_key: text(1, 256), model_id: idSchema, model_revision: text(1, 128), preprocess_version: text(1, 128),
  dimension: z.int().min(1).max(4096), sha256: z.string().regex(/^[a-f0-9]{64}(?![\s\S])/), active: z.boolean(),
})

// Reject original prototype-like keys before Zod can discard them.
const registrySchema: z.ZodType<AIModelRegistry> = z.unknown().refine((value) => {
  if (!noPrototypeKey(value)) return false
  const rows = (value as { data?: unknown }).data
  return Array.isArray(rows) && rows.length <= 500 && rows.every(noPrototypeKey)
}).pipe(z.strictObject({ data: z.array(modelSchema).max(500) })
  .refine((registry) => orderedUTF8(registry.data.map((model) => model.model_key))))

// One caller-cancellable live read; no persistence, automatic retry or ETag.
export async function fetchAIModelRegistry(signal: AbortSignal): Promise<AIModelRegistry> {
  return requestData(signal, (signal) => apiClient.GET('/ai/models', { signal }), registrySchema, 8_000,
    (_registry, response) => !response.headers.has('ETag'))
}
