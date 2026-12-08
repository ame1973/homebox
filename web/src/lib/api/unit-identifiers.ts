import { z } from 'zod'
import { apiClient, requestData, writeHeaders } from './client'
import { cursorSchema, idSchema, input, noPrototypeKey, orderedUTF8, pageQuerySchema, text } from './domain'
import { validLivePage } from './purchases'
import type { components } from './schema'

export type UnitIdentifierMatch = components['schemas']['UnitIdentifierMatch']
export type UnitIdentifierPage = components['schemas']['UnitIdentifierList']
export type UnitIdentifierInput = components['schemas']['UnitIdentifierSearchInput']
export type UnitIdentifierContext = Readonly<{ csrfToken: string; signal: AbortSignal }>

// Field bounds keep JSON below 128 KiB even when every control is escaped.
const bodySchema: z.ZodType<UnitIdentifierInput> = z.unknown().refine(noPrototypeKey)
  .pipe(pageQuerySchema.extend({ value: text(1, 10000) }))

const matchSchema: z.ZodType<UnitIdentifierMatch> = z.strictObject({
  unit_id: idSchema, item_id: idSchema, item_name: text(1, 300), item_status: z.enum(['active', 'archived']),
  unit_status: z.enum(['stored', 'in_use', 'lent', 'lost', 'retired', 'disposed']), location_id: idSchema.nullable(),
  asset_code_match: z.boolean(), serial_number_match: z.boolean(),
}).refine((match) => match.asset_code_match || match.serial_number_match)

// Validate original keys before Zod can discard an own __proto__ property.
const pageSchema: z.ZodType<UnitIdentifierPage> = z.unknown().refine((value) => {
  if (!noPrototypeKey(value)) return false
  const rows = (value as { data?: unknown }).data
  return Array.isArray(rows) && rows.length <= 100 && rows.every(noPrototypeKey)
}).pipe(z.strictObject({ data: z.array(matchSchema).max(100), next_cursor: cursorSchema().nullable() })
  .refine((page) => orderedUTF8(page.data.map((match) => match.unit_id))))

// The POST gate requires an unrelated key, but this read creates no receipt.
export async function fetchUnitIdentifierPage(body: UnitIdentifierInput, context: UnitIdentifierContext): Promise<UnitIdentifierPage> {
  const values = input(bodySchema, body)
  return requestData(context.signal, (signal) => apiClient.POST('/search/unit-identifiers', {
    signal, body: values, params: { header: writeHeaders({ csrfToken: context.csrfToken, signal, idempotencyKey: crypto.randomUUID() }) },
  }), pageSchema, 8_000,
    (page, response) => validLivePage(page, response, values))
}
