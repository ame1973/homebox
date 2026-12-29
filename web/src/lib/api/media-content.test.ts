import { beforeEach, expect, it, vi } from 'vitest'
import type { Media } from './media'

const fetchMock = vi.fn<typeof fetch>()
const image: Media = { id: 'photo', revision: 7, mime_type: 'image/png', verification: 'verified', width: 2, height: 3,
  bytes: 3, sha256: 'ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad', thumb_url: null, thumb_sha256: null }
const headers = { 'Content-Type': 'image/png', 'Cache-Control': 'no-store', 'X-Content-Type-Options': 'nosniff', ETag: '"7"', 'Content-Length': '3' }
const signal = () => new AbortController().signal
beforeEach(() => { vi.resetModules(); fetchMock.mockReset(); vi.stubGlobal('fetch', fetchMock) })

it('binds one bounded binary response to the requested Media record', async () => {
  const { fetchMediaContent } = await import('./media-content')
  fetchMock.mockResolvedValue(new Response('abc', { headers }))
  const blob = await fetchMediaContent(image, signal())
  expect(blob.type).toBe('image/png')
  expect(blob.size).toBe(3)
  expect(fetchMock).toHaveBeenCalledTimes(1)
  expect(fetchMock.mock.calls[0]?.[0]).toMatchObject({ method: 'GET', url: 'http://localhost/api/v1/media/photo/content', credentials: 'same-origin', cache: 'no-store', redirect: 'error' })
})

const invalidHeaders: Record<string, string>[] = [{ ETag: '"8"' }, { 'Cache-Control': 'public' }, { 'Content-Type': 'image/jpeg' }, { 'X-Content-Type-Options': '' }, { 'Content-Length': '4' }, { 'Content-Range': 'bytes 0-2/5' }]
it.each(invalidHeaders)('rejects unexpected headers %o', async (extra) => {
  const { fetchMediaContent } = await import('./media-content')
  fetchMock.mockResolvedValue(new Response('abc', { headers: { ...headers, ...extra } }))
  await expect(fetchMediaContent(image, signal())).rejects.toMatchObject({ code: 'INVALID_RESPONSE' })
})

it.each(['ab', 'abcd', 'abd'])('withholds truncated, oversized or mismatched bytes: %s', async (body) => {
  const { fetchMediaContent } = await import('./media-content')
  fetchMock.mockResolvedValue(new Response(body, { headers }))
  await expect(fetchMediaContent(image, signal())).rejects.toMatchObject({ code: 'INVALID_RESPONSE' })
})

it.each([
  [429, 'RATE_LIMITED', '60', 60],
  [503, 'SERVICE_UNAVAILABLE', '1', 1],
  [503, 'SERVICE_UNAVAILABLE', undefined, undefined],
  [503, 'SERVICE_UNAVAILABLE', '1, 2', undefined],
] as const)('reads a %i delay without retrying the original (%s, %s)', async (status, code, header, retryAfterSeconds) => {
  const { fetchMediaContent } = await import('./media-content')
  fetchMock.mockResolvedValue(Response.json({ error: { code } }, {
    status, headers: header === undefined ? {} : { 'Retry-After': header },
  }))
  await expect(fetchMediaContent(image, signal())).rejects.toMatchObject({ code, status, retryAfterSeconds })
  expect(fetchMock).toHaveBeenCalledTimes(1)
})

it('withholds invalid sources and never retries on session loss', async () => {
  const { fetchMediaContent } = await import('./media-content')
  for (const invalid of [{ verification: 'unverified' as const }, { id: '..' }, { id: 'a/b' }, { bytes: 33 << 20 }, { width: 16385 }, { mime_type: 'image/webp' }]) {
    await expect(fetchMediaContent({ ...image, ...invalid }, signal())).rejects.toMatchObject({ code: 'VALIDATION_ERROR' })
  }
  const controller = new AbortController()
  controller.abort()
  await expect(fetchMediaContent(image, controller.signal)).rejects.toMatchObject({ code: 'REQUEST_ABORTED' })
  expect(fetchMock).not.toHaveBeenCalled()
  fetchMock.mockResolvedValue(Response.json({ error: { code: 'AUTHENTICATION_REQUIRED' } }, { status: 401 }))
  await expect(fetchMediaContent(image, signal())).rejects.toMatchObject({ code: 'AUTHENTICATION_REQUIRED', status: 401 })
  expect(fetchMock).toHaveBeenCalledTimes(1)
})
