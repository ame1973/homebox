import { createQuerySerializer } from 'openapi-fetch'
import { z } from 'zod'
import { apiClient, requestData, validText } from './client'
import { cursorSchema, idSchema, input, noPrototypeKey, orderedUTF8, pageQuerySchema, text } from './domain'
import { validLivePage } from './purchases'
import type { components, operations } from './schema'

export type UnitIdentifierMatch = components['schemas']['UnitIdentifierMatch']
export type UnitIdentifierPage = components['schemas']['UnitIdentifierList']
export type UnitIdentifierQuery = operations['get_search_unit_identifiers']['parameters']['query']

const serializeQuery = createQuerySerializer<UnitIdentifierQuery>()
const querySchema: z.ZodType<UnitIdentifierQuery> = z.unknown().refine(noPrototypeKey)
  .pipe(pageQuerySchema.extend({ value: text(1, 10000) }))
  .refine((query) => Object.values(query).every((value) => typeof value !== 'string' || validText(value, 0, value.length)) &&
    serializeQuery(query).length <= 16_384)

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

// A retained location is not physical-presence evidence, especially after disposal.
export async function fetchUnitIdentifierPage(query: UnitIdentifierQuery, signal: AbortSignal): Promise<UnitIdentifierPage> {
  const values = input(querySchema, query)
  return requestData(signal, (signal) => apiClient.GET('/search/unit-identifiers', { signal, params: { query: values } }), pageSchema, 8_000,
    (page, response) => validLivePage(page, response, values))
}
