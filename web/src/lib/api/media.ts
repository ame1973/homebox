import { createQuerySerializer } from 'openapi-fetch'
import { z } from 'zod'
import { apiClient, requestData, validText } from './client'
import { cursorSchema, idSchema, input, noPrototypeKey, orderedUTF8, pageQuerySchema, pathIDSchema, resourceRequest, revisionSchema, text } from './domain'
import { ownedQuerySchema, validLivePage } from './purchases'
import type { components, operations } from './schema'

export type Media = components['schemas']['Media']
export type MediaPage = components['schemas']['MediaList']
export type MediaLink = components['schemas']['MediaLink']
export type MediaLinkView = components['schemas']['MediaLinkView']
export type MediaLinkPage = components['schemas']['MediaLinkList']
export type MediaOwnerType = MediaLink['owner_type']
export type MediaPageQuery = NonNullable<operations['get_media']['parameters']['query']>
export type MediaLinkPageQuery = NonNullable<operations['get_media_id_links']['parameters']['query']>
type OwnerQuery = NonNullable<operations['get_media_links']['parameters']['query']>
type MediaIdentityPageQuery = operations['get_media_membership_by_identity']['parameters']['query']

const digestSchema = z.string().regex(/^[a-f0-9]{64}(?![\s\S])/)
const thumbnailPath = /^\/api\/v1\/media\/((?:[A-Za-z0-9._~!$&'()*+,;=:@-]|%[0-9A-Fa-f]{2})+)\/thumbnail(?![\s\S])/
const thumbnailSchema = z.string().max(2048).regex(thumbnailPath)

function matchesThumbnail(id: string, url: string): boolean {
  const match = thumbnailPath.exec(url)
  if (!match || !pathIDSchema.safeParse(id).success) return false
  try { return decodeURIComponent(match[1] ?? '') === id } catch { return false }
}

// Retained claims stay readable without asserting that any image bytes exist.
// A thumbnail URL is meaningful only when paired, verified and scoped to this ID.
export const mediaSchema: z.ZodType<Media> = z.strictObject({
  id: idSchema, revision: revisionSchema, sha256: digestSchema, mime_type: text(1, 100), verification: z.enum(['verified', 'unverified']),
  width: revisionSchema, height: revisionSchema, bytes: revisionSchema, thumb_url: thumbnailSchema.nullable(), thumb_sha256: digestSchema.nullable(),
}).refine((media) => {
  if (media.verification === 'unverified') return media.thumb_url === null && media.thumb_sha256 === null
  if (!['image/jpeg', 'image/png', 'image/webp'].includes(media.mime_type)) return false
  return media.thumb_url === null ? media.thumb_sha256 === null : media.thumb_sha256 !== null && matchesThumbnail(media.id, media.thumb_url)
})

const globalPageSchema: z.ZodType<MediaPage> = z.unknown().refine((value) => {
  if (!noPrototypeKey(value)) return false
  const rows = (value as { data?: unknown }).data
  return Array.isArray(rows) && rows.length <= 100 && rows.every(noPrototypeKey)
}).pipe(z.strictObject({ data: z.array(mediaSchema).max(100), next_cursor: cursorSchema().nullable() })
  .refine((page) => new Set(page.data.map((media) => media.id)).size === page.data.length))

const ownerTypeSchema = z.enum(['item', 'unit', 'location'])
const linkFields = { id: idSchema, revision: revisionSchema, media_id: idSchema, owner_type: ownerTypeSchema, owner_id: idSchema,
  is_cover: z.boolean(), sort_order: z.int(), description: text(0, 10000) }
export const mediaLinkSchema: z.ZodType<MediaLink> = z.strictObject(linkFields)
export const mediaLinkViewSchema: z.ZodType<MediaLinkView> = z.strictObject({ ...linkFields, media: mediaSchema })
  .refine((link) => link.media_id === link.media.id)
const mediaPageSchema: z.ZodType<MediaLinkPage> = z.strictObject({ data: z.array(mediaLinkViewSchema).max(100), next_cursor: cursorSchema().nullable() })
  .refine((page) => {
    const links = new Set<string>(), media = new Map<string, string>()
    for (const link of page.data) {
      const snapshot = JSON.stringify(link.media)
      if (links.has(link.id) || media.has(link.media_id) && media.get(link.media_id) !== snapshot) return false
      links.add(link.id)
      media.set(link.media_id, snapshot)
    }
    return true
  })

const serializeMediaQuery = createQuerySerializer<MediaPageQuery>()
const globalPageQuerySchema: z.ZodType<MediaPageQuery> = z.unknown().refine(noPrototypeKey).pipe(
  pageQuerySchema.extend({ sha256: digestSchema.optional() })
    .refine((query) => Object.values(query).every((value) => typeof value !== 'string' || validText(value, 0, value.length)) &&
      serializeMediaQuery(query).length <= 16_384),
)
const serializeOwnerQuery = createQuerySerializer<OwnerQuery>()
const ownerQuerySchema = pageQuerySchema.extend({ owner_type: ownerTypeSchema, owner_id: idSchema })
  .refine((query) => Object.values(query).every((value) => typeof value !== 'string' || validText(value, 0, value.length)) && serializeOwnerQuery(query).length <= 16_384)
const serializeIdentityQuery = createQuerySerializer<MediaIdentityPageQuery>()
const identityPageQuerySchema = pageQuerySchema.extend({ id: idSchema })
  .refine((query) => Object.values(query).every((value) => typeof value !== 'string' || validText(value, 0, value.length)) && serializeIdentityQuery(query).length <= 16_384)

export async function fetchMedia(id: string, signal: AbortSignal): Promise<Media> {
  const resourceID = input(idSchema, id), addressable = pathIDSchema.safeParse(resourceID).success
  return resourceRequest(mediaSchema, signal, (signal) => !addressable
    ? apiClient.GET('/media-by-identity', { signal, params: { query: { id: resourceID } } })
    : resourceID === 'links'
      ? apiClient.GET('/media/{id}/view', { signal, params: { path: { id: resourceID } } })
      : apiClient.GET('/media/{id}', { signal, params: { path: { id: resourceID } } }), { id: resourceID }, 8_000)
}

// Discovery is a single live metadata page, not a membership or file proof.
export async function fetchMediaPage(query: MediaPageQuery, signal: AbortSignal): Promise<MediaPage> {
  const values = input(globalPageQuerySchema, query)
  return requestData(signal, (signal) => apiClient.GET('/media', { signal, params: { query: values } }), globalPageSchema, 8_000,
    (page, response) => validLivePage(page, response, values) && (values.sha256 === undefined ||
      page.data.every((media) => media.sha256 === values.sha256) && orderedUTF8(page.data.map((media) => media.id))))
}

export async function fetchMediaLinksPage(mediaID: string, query: MediaLinkPageQuery, signal: AbortSignal): Promise<MediaLinkPage> {
  const selected = input(idSchema, mediaID)
  const values = input(ownedQuerySchema, query)
  const exact = pathIDSchema.safeParse(selected).success ? undefined : input(identityPageQuerySchema, { ...values, id: selected })
  return requestData(signal, (signal) => exact
    ? apiClient.GET('/media-by-identity/links', { signal, params: { query: exact } })
    : apiClient.GET('/media/{id}/links', { signal, params: { path: { id: selected }, query: values } }), mediaPageSchema, 8_000,
    (page, response) => validLivePage(page, response, values) && page.data.every((link) => link.media_id === selected))
}

export async function fetchOwnerMediaLinksPage(ownerType: MediaOwnerType, ownerID: string, query: MediaLinkPageQuery, signal: AbortSignal): Promise<MediaLinkPage> {
  const paging = input(pageQuerySchema, query)
  const values = input(ownerQuerySchema, { ...paging, owner_type: ownerType, owner_id: ownerID })
  return requestData(signal, (signal) => apiClient.GET('/media/links', { signal, params: { query: values } }), mediaPageSchema, 8_000,
    (page, response) => validLivePage(page, response, values) && page.data.every((link) => link.owner_type === values.owner_type && link.owner_id === values.owner_id))
}
