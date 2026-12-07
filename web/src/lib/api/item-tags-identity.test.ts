import { beforeEach, expect, it, vi } from 'vitest'

const fetchMock = vi.fn<typeof fetch>()
const signal = () => new AbortController().signal
const tag = { id: 'tag/\0😀', name: ' Exact é\0 ', revision: 7 }
const page = { data: [tag], next_cursor: null }
const reply = (value: unknown, headers: HeadersInit = {}, status = 200) => Response.json(value, { status, headers })

beforeEach(() => { vi.resetModules(); fetchMock.mockReset(); vi.stubGlobal('fetch', fetchMock) })

it.each(['ordinary', 'legacy/item\0😀', '\0', '.', '..', 'back\\slash', 'literal%2F', 'name+plus', 'semi;colon', "quote'group", 'star*value', 'paren(value)', 'space here', '界'.repeat(128)])(
  'reads one exact Item Tag page for retained identity %j', async (id) => {
    fetchMock.mockResolvedValue(reply(page))
    const { fetchItemTagsPageByIdentity } = await import('./catalog-links')
    expect(await fetchItemTagsPageByIdentity(id, { limit: 1, cursor: 'prior+/=?#' }, signal())).toEqual(page)
    const request = fetchMock.mock.calls[0]![0] as Request, url = new URL(request.url)
    expect(url.pathname).toBe('/api/v1/item-tags-by-identity')
    expect(url.searchParams.getAll('id')).toEqual([id])
    expect(url.searchParams.getAll('limit')).toEqual(['1'])
    expect(url.searchParams.getAll('cursor')).toEqual(['prior+/=?#'])
    expect(request.method).toBe('GET'); expect(request.cache).toBe('no-store'); expect(request.credentials).toBe('same-origin')
    expect(await request.text()).toBe(''); expect(request.headers.has('If-Match')).toBe(false); expect(fetchMock).toHaveBeenCalledTimes(1)
  },
)

it('does not silently add defaults or follow a continuation', async () => {
  fetchMock.mockResolvedValue(reply({ data: Array.from({ length: 50 }, (_, i) => ({ ...tag, id: String(i) })), next_cursor: 'next' }))
  const { fetchItemTagsPageByIdentity } = await import('./catalog-links')
  const result = await fetchItemTagsPageByIdentity('item', {}, signal())
  expect(result.data).toHaveLength(50); expect(result.next_cursor).toBe('next')
  const url = new URL((fetchMock.mock.calls[0]![0] as Request).url)
  expect([...url.searchParams.entries()]).toEqual([['id', 'item']]); expect(fetchMock).toHaveBeenCalledTimes(1)
})

it.each(['', '\ud800', '😀'.repeat(129)])('rejects invalid exact identity %j before sending', async (id) => {
  const { fetchItemTagsPageByIdentity } = await import('./catalog-links')
  await expect(fetchItemTagsPageByIdentity(id, {}, signal())).rejects.toMatchObject({ code: 'VALIDATION_ERROR' })
  expect(fetchMock).not.toHaveBeenCalled()
})

it.each([{ limit: 0 }, { limit: 101 }, { limit: 1.5 }, { cursor: '' }, { cursor: '😀'.repeat(513) }, { cursor: '\ud800' },
  { id: 'other' }, { extra: true }, JSON.parse('{"__proto__":{"id":"other"}}')])('rejects invalid exact-page query %#', async (query) => {
  const { fetchItemTagsPageByIdentity } = await import('./catalog-links')
  await expect(fetchItemTagsPageByIdentity('item', query as never, signal())).rejects.toMatchObject({ code: 'VALIDATION_ERROR' })
  expect(fetchMock).not.toHaveBeenCalled()
})

it.each([
  null, {}, { data: [], next_cursor: undefined }, { data: null, next_cursor: null },
  { data: [tag, tag], next_cursor: null }, { data: [{ ...tag, revision: 0 }], next_cursor: null },
  { data: [{ ...tag, name: '\ud800' }], next_cursor: null }, { data: [tag], next_cursor: '' },
  { data: [tag], next_cursor: 'same' }, { data: [tag], next_cursor: 'next' },
  { data: [tag, { ...tag, id: 'other' }, { ...tag, id: 'third' }], next_cursor: null },
  { ...page, extra: 'private' }, JSON.parse('{"data":[],"next_cursor":null,"__proto__":{"private":true}}'),
  { data: [JSON.parse(JSON.stringify(tag).replace(/}$/, ',"__proto__":{"private":true}}'))], next_cursor: null },
])('rejects malformed, incomplete, oversized or cyclic response %#', async (value) => {
  fetchMock.mockResolvedValue(reply(value))
  const { fetchItemTagsPageByIdentity } = await import('./catalog-links')
  await expect(fetchItemTagsPageByIdentity('item', { limit: 2, cursor: 'same' }, signal())).rejects.toMatchObject({ code: 'INVALID_RESPONSE', status: 200 })
  expect(fetchMock).toHaveBeenCalledTimes(1)
})

it('rejects discarded prototype keys in all four existing owned-page shapes too', async () => {
  const api = await import('./catalog-links')
  const reads = [api.fetchItemBarcodesPage, api.fetchItemAliasesPage, api.fetchItemAttributesPage, api.fetchItemTagsPage]
  const rows = [
    { id: 'barcode', item_id: 'item', revision: 1, symbology: 'OTHER', raw_value: 'raw', normalized_value: 'raw' },
    { id: 'alias', item_id: 'item', revision: 1, alias: 'Alias' },
    { id: 'attribute', item_id: 'item', revision: 1, attribute_key: 'key', attribute_value: '' }, tag,
  ]
  for (const [index, read] of reads.entries()) {
    const row = rows[index]!
    fetchMock.mockResolvedValueOnce(reply(JSON.parse(JSON.stringify({ data: [row], next_cursor: null }).replace(/}$/, ',"__proto__":true}'))))
    await expect(read('item', {}, signal())).rejects.toMatchObject({ code: 'INVALID_RESPONSE' })
    const modified = JSON.parse(JSON.stringify(row).replace(/}$/, ',"__proto__":true}'))
    fetchMock.mockResolvedValueOnce(reply({ data: [modified], next_cursor: null }))
    await expect(read('item', {}, signal())).rejects.toMatchObject({ code: 'INVALID_RESPONSE' })
  }
  expect(fetchMock).toHaveBeenCalledTimes(8)
})

it('rejects a list ETag, preserves empty terminal pages and never retries an error', async () => {
  const { fetchItemTagsPageByIdentity } = await import('./catalog-links')
  fetchMock.mockResolvedValueOnce(reply(page, { ETag: '"7"' }))
  await expect(fetchItemTagsPageByIdentity('item', {}, signal())).rejects.toMatchObject({ code: 'INVALID_RESPONSE' })
  fetchMock.mockResolvedValueOnce(reply({ data: [], next_cursor: null }))
  expect(await fetchItemTagsPageByIdentity('item', { cursor: 'prior' }, signal())).toEqual({ data: [], next_cursor: null })
  fetchMock.mockResolvedValueOnce(reply({ error: { code: 'SERVICE_UNAVAILABLE', request_id: 'safe-id', message: 'private' } }, {}, 503))
  const error = await fetchItemTagsPageByIdentity('item', {}, signal()).catch((cause: unknown) => cause)
  expect(error).toMatchObject({ code: 'SERVICE_UNAVAILABLE', status: 503, requestId: 'safe-id' })
  expect(JSON.stringify(error)).not.toContain('private'); window.dispatchEvent(new Event('online')); expect(fetchMock).toHaveBeenCalledTimes(3)
})

it('honors pre-cancellation and discards a late response', async () => {
  const { fetchItemTagsPageByIdentity } = await import('./catalog-links')
  const controller = new AbortController(); controller.abort()
  await expect(fetchItemTagsPageByIdentity('item', {}, controller.signal)).rejects.toMatchObject({ code: 'REQUEST_ABORTED' })
  expect(fetchMock).not.toHaveBeenCalled()
  let release!: (response: Response) => void
  fetchMock.mockImplementationOnce(() => new Promise((resolve) => { release = resolve }))
  const active = new AbortController(), pending = fetchItemTagsPageByIdentity('item', {}, active.signal)
  active.abort(); release(reply(page))
  await expect(pending).rejects.toMatchObject({ code: 'REQUEST_ABORTED' })
  expect(fetchMock).toHaveBeenCalledTimes(1)
})
