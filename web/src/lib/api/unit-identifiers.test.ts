import { beforeEach, describe, expect, it, vi } from 'vitest'

const fetchMock = vi.fn<typeof fetch>()
const signal = () => new AbortController().signal
const context = (current = signal()) => ({ csrfToken: 'C'.repeat(43), signal: current })
const reply = (data: unknown, etag?: string, status = 200) => Response.json(data, { status, headers: etag === undefined ? {} : { ETag: etag } })
const request = () => fetchMock.mock.lastCall?.[0] as Request
const first = { unit_id: '\0unit', item_id: 'item/a', item_name: 'Private item', item_status: 'active', unit_status: 'stored',
  location_id: 'place\0id', asset_code_match: false, serial_number_match: true } as const
const second = { ...first, unit_id: 'unit-2', item_status: 'archived', unit_status: 'disposed', location_id: null } as const

beforeEach(() => { vi.resetModules(); fetchMock.mockReset(); vi.stubGlobal('fetch', fetchMock) })

describe('exact Unit identifier discovery', () => {
  it('sends identifiers only in a protected same-origin JSON body', async () => {
    const api = await import('./unit-identifiers')
    const result = { data: [first, { ...second, asset_code_match: true }], next_cursor: null }
    fetchMock.mockResolvedValueOnce(reply(result))
    const value = '  \0Serial é +001  ', cursor = 'PRIVATE-CURSOR'
    expect(await api.fetchUnitIdentifierPage({ value, cursor }, context())).toEqual(result)
    expect(fetchMock).toHaveBeenCalledTimes(1)
    const sent = request(), url = new URL(sent.url)
    expect(url.pathname).toBe('/api/v1/search/unit-identifiers'); expect(url.search).toBe('')
    expect(sent.url).not.toContain(value); expect(sent.url).not.toContain(cursor)
    expect(sent.method).toBe('POST'); expect(sent.cache).toBe('no-store'); expect(sent.credentials).toBe('same-origin'); expect(sent.redirect).toBe('error')
    expect(sent.headers.get('Content-Type')).toContain('application/json')
    expect(sent.headers.get('X-CSRF-Token')).toBe('C'.repeat(43))
    expect(sent.headers.get('Idempotency-Key')).toMatch(/^[0-9a-f-]{36}$/)
    expect(sent.headers.get('Idempotency-Key')).not.toContain(value)
    expect(sent.headers.get('X-HomeBox-Client-Version')).toBeTruthy()
    expect(sent.headers.has('Authorization')).toBe(false); expect(sent.headers.has('If-Match')).toBe(false)
    expect(await sent.json()).toEqual({ value, cursor })
  })

  it('keeps full-width Unicode and control values and cursors inside the bounded body', async () => {
    const api = await import('./unit-identifiers')
    const value = '😀'.repeat(10000), cursor = '😀'.repeat(512)
    fetchMock.mockResolvedValueOnce(reply({ data: [first], next_cursor: 'next' }))
    expect(await api.fetchUnitIdentifierPage({ value, cursor, limit: 1 }, context())).toEqual({ data: [first], next_cursor: 'next' })
    expect(new URL(request().url).search).toBe('')
    expect(await request().clone().json()).toEqual({ value, cursor, limit: 1 })
    expect(new TextEncoder().encode(await request().text()).byteLength).toBeLessThanOrEqual(131_072)
    fetchMock.mockResolvedValueOnce(reply({ data: [], next_cursor: null }))
    const controls = '\0'.repeat(10000), controlCursor = '\0'.repeat(2048)
    await api.fetchUnitIdentifierPage({ value: controls, cursor: controlCursor }, context())
    expect(new URL(request().url).search).toBe('')
    expect(await request().clone().json()).toEqual({ value: controls, cursor: controlCursor })
    expect(new TextEncoder().encode(await request().text()).byteLength).toBeLessThanOrEqual(131_072)
  })

  it('rejects malformed and overlong body fields before sending', async () => {
    const api = await import('./unit-identifiers')
    for (const query of [
      {}, { value: '' }, { value: 123 }, { value: 'x'.repeat(10001) }, { value: '\uD800' }, { value: '😀'.repeat(10001) },
      { value: 'x', limit: 0 }, { value: 'x', limit: 101 }, { value: 'x', limit: 1.5 },
      { value: 'x', cursor: '' }, { value: 'x', cursor: '😀'.repeat(512) + 'x' }, { value: 'x', cursor: '\uD800' },
      { value: 'x', unknown: 'private' }, JSON.parse('{"value":"x","__proto__":{"private":true}}'),
    ]) {
      await expect(api.fetchUnitIdentifierPage(query as never, context())).rejects.toMatchObject({ code: 'VALIDATION_ERROR' })
    }
    expect(fetchMock).not.toHaveBeenCalled()
  })

  it('rejects malformed, duplicate, misordered, overfull, falsely ETagged or incomplete responses', async () => {
    const api = await import('./unit-identifiers')
    const invalid = [
      {}, { data: [] }, { data: null, next_cursor: null }, { data: [], next_cursor: '' },
      { data: [], next_cursor: '😀'.repeat(512) + 'x' }, { data: [first], next_cursor: 'unexpected' },
      { data: [first, first], next_cursor: null }, { data: [second, first], next_cursor: null },
      { data: [{ ...first, unit_id: '' }], next_cursor: null }, { data: [{ ...first, unit_id: '😀'.repeat(129) }], next_cursor: null },
      { data: [{ ...first, item_id: '\uD800' }], next_cursor: null }, { data: [{ ...first, item_name: '' }], next_cursor: null },
      { data: [{ ...first, location_id: '' }], next_cursor: null }, { data: [{ ...first, unit_status: 'active' }], next_cursor: null },
      { data: [{ ...first, item_status: 'deleted' }], next_cursor: null }, { data: [{ ...first, asset_code_match: false, serial_number_match: false }], next_cursor: null },
      { data: [{ ...first, serial_number: 'private' }], next_cursor: null }, { data: [first], next_cursor: null, private: 'secret' },
      { data: Array.from({ length: 101 }, (_, index) => ({ ...first, unit_id: `id-${index}` })), next_cursor: null },
      JSON.parse('{"data":[],"next_cursor":null,"__proto__":{"private":true}}'),
      { data: [JSON.parse(JSON.stringify(first).replace(/}$/, ',"__proto__":{"private":true}}'))], next_cursor: null },
    ]
    for (const data of invalid) {
      fetchMock.mockResolvedValueOnce(reply(data))
      await expect(api.fetchUnitIdentifierPage({ value: '001' }, context())).rejects.toMatchObject({ code: 'INVALID_RESPONSE' })
    }
    fetchMock.mockResolvedValueOnce(reply({ data: [first], next_cursor: null }, '"1"'))
    await expect(api.fetchUnitIdentifierPage({ value: '001' }, context())).rejects.toMatchObject({ code: 'INVALID_RESPONSE' })
    fetchMock.mockResolvedValueOnce(reply({ data: [first, second], next_cursor: null }))
    await expect(api.fetchUnitIdentifierPage({ value: '001', limit: 1 }, context())).rejects.toMatchObject({ code: 'INVALID_RESPONSE' })
    fetchMock.mockResolvedValueOnce(reply({ data: [first], next_cursor: 'same' }))
    await expect(api.fetchUnitIdentifierPage({ value: '001', limit: 1, cursor: 'same' }, context())).rejects.toMatchObject({ code: 'INVALID_RESPONSE' })
  })

  it('checks SQLite UTF-8 byte order rather than JavaScript UTF-16 order', async () => {
    const api = await import('./unit-identifiers')
    const low = { ...first, unit_id: '' }, high = { ...first, unit_id: '😀' }
    fetchMock.mockResolvedValueOnce(reply({ data: [low, high], next_cursor: null }))
    expect((await api.fetchUnitIdentifierPage({ value: 'x' }, context())).data).toEqual([low, high])
    fetchMock.mockResolvedValueOnce(reply({ data: [high, low], next_cursor: null }))
    await expect(api.fetchUnitIdentifierPage({ value: 'x' }, context())).rejects.toMatchObject({ code: 'INVALID_RESPONSE' })
  })

  it('returns safe errors without hidden retry, paging or browser persistence', async () => {
    const spies = [vi.spyOn(localStorage, 'getItem'), vi.spyOn(localStorage, 'setItem'), vi.spyOn(sessionStorage, 'getItem'),
      vi.spyOn(sessionStorage, 'setItem'), vi.spyOn(document, 'cookie', 'get'), vi.spyOn(document, 'cookie', 'set')]
    const database = vi.fn(), cache = vi.fn()
    vi.stubGlobal('indexedDB', { open: database }); vi.stubGlobal('caches', { open: cache })
    const api = await import('./unit-identifiers')
    fetchMock.mockResolvedValueOnce(reply({ error: { code: 'INVALID_CURSOR', message: 'secret', details: { file: '/private' } } }, undefined, 400))
    const failure = await api.fetchUnitIdentifierPage({ value: '001', cursor: 'stale' }, context()).catch((error: unknown) => error)
    expect(failure).toMatchObject({ code: 'INVALID_CURSOR', status: 400 })
    expect(JSON.stringify(failure)).not.toMatch(/secret|private|details|cause/)
    const firstKey = request().headers.get('Idempotency-Key')
    fetchMock.mockRejectedValueOnce(new TypeError('private transport detail'))
    await expect(api.fetchUnitIdentifierPage({ value: '001' }, context())).rejects.toMatchObject({ code: 'NETWORK_ERROR' })
    expect(request().headers.get('Idempotency-Key')).not.toBe(firstKey)
    window.dispatchEvent(new Event('online'))
    expect(fetchMock).toHaveBeenCalledTimes(2)
    for (const spy of [...spies, database, cache]) expect(spy).not.toHaveBeenCalled()
  })

  it('honors caller cancellation and the eight-second deadline', async () => {
    vi.useFakeTimers()
    try {
      const api = await import('./unit-identifiers')
      fetchMock.mockImplementation((input) => new Promise((_resolve, reject) => {
        (input as Request).signal.addEventListener('abort', () => reject(new DOMException('Aborted', 'AbortError')), { once: true })
      }))
      const early = new AbortController(); early.abort()
      await expect(api.fetchUnitIdentifierPage({ value: '001' }, context(early.signal))).rejects.toMatchObject({ code: 'REQUEST_ABORTED' })
      const later = new AbortController()
      const aborted = expect(api.fetchUnitIdentifierPage({ value: '001' }, context(later.signal))).rejects.toMatchObject({ code: 'REQUEST_ABORTED' })
      later.abort(); await aborted
      const timed = expect(api.fetchUnitIdentifierPage({ value: '001' }, context())).rejects.toMatchObject({ code: 'REQUEST_TIMEOUT' })
      await vi.advanceTimersByTimeAsync(7999); expect(request().signal.aborted).toBe(false)
      await vi.advanceTimersByTimeAsync(1); await timed
      expect(fetchMock).toHaveBeenCalledTimes(2); expect(vi.getTimerCount()).toBe(0)
    } finally { vi.useRealTimers() }
  })
})
