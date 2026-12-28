import { z } from 'zod'
import { ApiError, apiClient, requestData } from './client'
import { input, pathIDSchema } from './domain'
import { mediaSchema, type Media } from './media'

export function supportsMediaContent(media: Media) {
  return pathIDSchema.safeParse(media.id).success && media.verification === 'verified' && ['image/jpeg', 'image/png'].includes(media.mime_type) &&
    media.bytes <= 32 * 1024 * 1024 && media.width <= 16384 && media.height <= 16384 && media.width * media.height <= 64_000_000
}

// Bind the bounded response to an already reviewed metadata record. Do not
// create a persistent URL or put private bytes in the query cache.
export async function fetchMediaContent(source: Media, signal: AbortSignal): Promise<Blob> {
  const media = input(mediaSchema, source)
  if (!supportsMediaContent(media)) throw new ApiError('VALIDATION_ERROR')
  const id = media.id
  return requestData(signal, async (current) => {
    const result = await apiClient.GET('/media/{id}/content', { params: { path: { id } }, parseAs: 'stream', signal: current })
    const { data, response } = result
    if (!response.ok) return result
    const headers = response.headers
    if (response.status !== 200 || !data || headers.get('Content-Type') !== media.mime_type || headers.get('ETag') !== `"${media.revision}"` ||
        headers.get('Cache-Control') !== 'no-store' || headers.get('X-Content-Type-Options') !== 'nosniff' ||
        headers.has('Content-Range') || headers.has('Content-Encoding') || headers.get('Content-Length') !== String(media.bytes)) {
      void response.body?.cancel().catch(() => {})
      throw new ApiError('INVALID_RESPONSE')
    }
    const reader = data.getReader()
    const bytes = new Uint8Array(media.bytes)
    let offset = 0
    try {
      while (true) {
        const { value, done } = await reader.read()
        if (done) break
        if (offset + value.byteLength > bytes.length) throw new ApiError('INVALID_RESPONSE')
        bytes.set(value, offset)
        offset += value.byteLength
      }
    } catch (error) {
      void reader.cancel().catch(() => {})
      throw error
    } finally { reader.releaseLock() }
    if (offset !== bytes.length) throw new ApiError('INVALID_RESPONSE')
    const digest = await crypto.subtle.digest('SHA-256', bytes)
    if (Array.from(new Uint8Array(digest), (byte) => byte.toString(16).padStart(2, '0')).join('') !== media.sha256) throw new ApiError('INVALID_RESPONSE')
    return { response, data: new Blob([bytes], { type: media.mime_type }) }
  }, z.instanceof(Blob))
}
